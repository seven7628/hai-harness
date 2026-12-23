package voice

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// FileStore is the local append-only VoiceStore (07 §3): one JSONL file per
// VoiceSession under root (~/.go-code/voice/<wsKey>). It tolerates a torn
// trailing line on Load and never rewrites or truncates existing history.
type FileStore struct {
	root string
	mu   sync.Mutex
}

func NewFileStore(root string) (*FileStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("voice: store root is required")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("voice: create store root: %w", err)
	}
	_ = os.Chmod(root, 0o700)
	return &FileStore{root: root}, nil
}

func (s *FileStore) fileFor(sessionID string) string {
	safe := strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', ':', '\x00', ' ', '\n', '\r', '\t':
			return '_'
		default:
			return r
		}
	}, sessionID)
	if safe == "" || safe == "." || safe == ".." {
		safe = "voice_session"
	}
	return filepath.Join(s.root, safe+".jsonl")
}

func (s *FileStore) Append(_ context.Context, sessionID string, rec PersistedRecord) error {
	if strings.TrimSpace(sessionID) == "" {
		return errors.New("voice: session id is required")
	}
	if rec.At.IsZero() {
		rec.At = time.Now()
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("voice: marshal record: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.fileFor(sessionID), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("voice: open store file: %w", err)
	}
	defer f.Close()
	_ = f.Chmod(0o600)
	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("voice: append store record: %w", err)
	}
	return nil
}

func (s *FileStore) Load(_ context.Context, sessionID string) ([]PersistedRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.fileFor(sessionID))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []PersistedRecord
	br := bufio.NewReaderSize(f, 64*1024)
	for {
		line, rerr := br.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		if len(line) > 0 {
			var rec PersistedRecord
			if err := json.Unmarshal(line, &rec); err == nil {
				out = append(out, rec)
			}
			// Torn/corrupt line: skip and keep the valid prefix (07 §3).
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return out, rerr
		}
	}
	return out, nil
}

func (s *FileStore) Close() error { return nil }
