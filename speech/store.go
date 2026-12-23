package speech

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/seven7628/hai-harness/core"
)

// LocalAudioStore 内容寻址音频存储（按 Segment 粒度存文件；不自动清理）。
//
// 目录布局：<root>/<sha[:2]>/<sha>.<ext>（权限 0700/0600）。
// 与 media.Store 分开：audio 不进媒体库/启动 GC，清理只能显式用户动作。
type LocalAudioStore struct {
	root string
	mu   sync.Mutex // 只保护同进程写同 sha 的竞态；文件本身原子 rename
}

// NewLocalAudioStore 创建（并确保）根目录；空 root 报错。
func NewLocalAudioStore(root string) (*LocalAudioStore, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, NewError(ErrCodeAudioStore, "audio store root is empty", false, nil)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, NewError(ErrCodeAudioStore, "create audio store root", false, err)
	}
	return &LocalAudioStore{root: root}, nil
}

// Root 返回存储根目录（诊断/清理命令用）。
func (s *LocalAudioStore) Root() string { return s.root }

// Put 写入音频并返回 core.MediaRef（内容寻址、幂等）。
func (s *LocalAudioStore) Put(ctx context.Context, data []byte, format AudioFormat, durationMs int64) (core.MediaRef, error) {
	if err := ctxErr(ctx); err != nil {
		return core.MediaRef{}, err
	}
	if len(data) == 0 {
		return core.MediaRef{}, NewError(ErrCodeInvalidInput, "empty audio data", false, nil)
	}
	f := format.Normalize()
	mime := MimeOfFormat(f)
	if mime == "" {
		return core.MediaRef{}, NewError(ErrCodeUnsupported, fmt.Sprintf("unsupported audio codec %q", f.Codec), false, nil)
	}
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	ref, err := core.NewAudioRef(sha, mime, int64(len(data)), durationMs, "语音合成片段")
	if err != nil {
		return core.MediaRef{}, NewError(ErrCodeAudioStore, "invalid audio ref", false, err)
	}
	ext := ExtOfMime(mime)
	if ext == "" {
		return core.MediaRef{}, NewError(ErrCodeUnsupported, fmt.Sprintf("unsupported audio mime %q", mime), false, nil)
	}
	path := s.pathFor(sha, ext)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return core.MediaRef{}, NewError(ErrCodeAudioStore, "mkdir audio shard", false, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(path); err == nil {
		return ref, nil // 同内容幂等命中
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return core.MediaRef{}, NewError(ErrCodeAudioStore, "create temp audio", false, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return core.MediaRef{}, NewError(ErrCodeAudioStore, "chmod temp audio", false, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return core.MediaRef{}, NewError(ErrCodeAudioStore, "write temp audio", false, err)
	}
	if err := tmp.Close(); err != nil {
		return core.MediaRef{}, NewError(ErrCodeAudioStore, "close temp audio", false, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return core.MediaRef{}, NewError(ErrCodeAudioStore, "commit audio", false, err)
	}
	cleanup = false
	return ref, nil
}

// MemoryAudioStore keeps audio in memory (text_speech default; 07 §3.3 says
// text_speech audio is not persisted unless explicitly exported).
type MemoryAudioStore struct {
	mu    sync.Mutex
	data  map[string][]byte
	order []string
	bytes int
}

const (
	memoryAudioMaxEntries = 64
	memoryAudioMaxBytes   = 64 << 20 // 64 MiB：长 text_speech 会话不得无限占内存
)

func NewMemoryAudioStore() *MemoryAudioStore {
	return &MemoryAudioStore{data: map[string][]byte{}}
}

func (s *MemoryAudioStore) evictLocked() {
	for len(s.order) > memoryAudioMaxEntries || s.bytes > memoryAudioMaxBytes {
		if len(s.order) == 0 {
			break
		}
		old := s.order[0]
		s.order = s.order[1:]
		if b, ok := s.data[old]; ok {
			s.bytes -= len(b)
			delete(s.data, old)
		}
	}
}

func (s *MemoryAudioStore) Put(ctx context.Context, data []byte, format AudioFormat, durationMs int64) (core.MediaRef, error) {
	if err := ctxErr(ctx); err != nil {
		return core.MediaRef{}, err
	}
	if len(data) == 0 {
		return core.MediaRef{}, NewError(ErrCodeInvalidInput, "empty audio data", false, nil)
	}
	f := format.Normalize()
	mime := MimeOfFormat(f)
	if mime == "" {
		return core.MediaRef{}, NewError(ErrCodeUnsupported, fmt.Sprintf("unsupported audio codec %q", f.Codec), false, nil)
	}
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	ref, err := core.NewAudioRef(sha, mime, int64(len(data)), durationMs, "语音合成片段")
	if err != nil {
		return core.MediaRef{}, NewError(ErrCodeAudioStore, "invalid audio ref", false, err)
	}
	s.mu.Lock()
	if _, ok := s.data[sha]; !ok {
		cp := append([]byte(nil), data...)
		s.data[sha] = cp
		s.order = append(s.order, sha)
		s.bytes += len(cp)
		s.evictLocked()
	}
	s.mu.Unlock()
	return ref, nil
}

func (s *MemoryAudioStore) Read(ref core.MediaRef) ([]byte, error) {
	if !core.IsAudioRef(ref) {
		return nil, NewError(ErrCodeInvalidInput, "invalid audio ref", false, nil)
	}
	s.mu.Lock()
	data, ok := s.data[ref.SHA256]
	s.mu.Unlock()
	if !ok {
		return nil, core.ErrMediaMissing
	}
	return append([]byte(nil), data...), nil
}

func (s *MemoryAudioStore) Path(core.MediaRef) (string, error) {
	return "", NewError(ErrCodeUnsupported, "memory audio store has no path", false, nil)
}

func (s *MemoryAudioStore) Delete(_ context.Context, ref core.MediaRef) error {
	s.mu.Lock()
	if b, ok := s.data[ref.SHA256]; ok {
		s.bytes -= len(b)
		delete(s.data, ref.SHA256)
	}
	s.mu.Unlock()
	return nil
}

// Read 读取音频字节。
func (s *LocalAudioStore) Read(ref core.MediaRef) ([]byte, error) {
	path, err := s.Path(ref)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, core.ErrMediaMissing
		}
		return nil, NewError(ErrCodeAudioStore, "read audio", false, err)
	}
	return data, nil
}

// Path 解析引用对应的本地路径（不读文件）。
func (s *LocalAudioStore) Path(ref core.MediaRef) (string, error) {
	if !core.IsAudioRef(ref) {
		return "", NewError(ErrCodeAudioStore, "not an audio ref", false, nil)
	}
	sha := strings.ToLower(strings.TrimSpace(ref.SHA256))
	if !isSHA256(sha) {
		return "", NewError(ErrCodeAudioStore, "bad audio sha", false, nil)
	}
	ext := ExtOfMime(ref.Mime)
	if ext == "" {
		return "", NewError(ErrCodeUnsupported, fmt.Sprintf("unsupported audio mime %q", ref.Mime), false, nil)
	}
	return s.pathFor(sha, ext), nil
}

// Delete 显式删除一个音频资产（幂等；用户动作/清理命令，不后台自动扫）。
func (s *LocalAudioStore) Delete(ctx context.Context, ref core.MediaRef) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	path, err := s.Path(ref)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return NewError(ErrCodeAudioStore, "delete audio", false, err)
	}
	return nil
}

func (s *LocalAudioStore) pathFor(sha, ext string) string {
	return filepath.Join(s.root, sha[:2], sha+"."+ext)
}

func isSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return NewError(ErrCodeCancelled, "context canceled", false, err)
	}
	return nil
}
