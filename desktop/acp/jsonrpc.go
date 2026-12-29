package acp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
)

// JSON-RPC 2.0 线格式（ACP v1，一行一条消息）。
const (
	jsonrpcVersion = "2.0"
	// maxLineBytes 是 ACP stdin 单行上限（32 MiB）：超过的行整体丢弃并回报
	// parse error，不终止连接（与 bridge 的 4 MiB 限制分开——图片 base64 在内）。
	maxLineBytes = 32 << 20
)

// rpcMessage 是入站消息的统一形状：请求 / 通知 / 响应共用。
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcError 是 JSON-RPC 错误对象；Data 携带稳定业务码（{"code":"..."}）。
// Data 用 any 而不是 map：客户端回包里的 error.data 可能是任意 JSON，用 map 会让
// 整个消息反序列化失败、把一个正常错误响应当成畸形行。
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// rpcResponse 是出站响应。ID 必须出现（无 id 时显式写 null，JSON-RPC 要求）。
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcNotification 是出站通知（无 id）。
type rpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

// rpcRequest 是适配器发往客户端的请求（session/request_permission、elicitation/create）。
type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

// rpcWriter 是 stdout 的单写者：所有响应与 session/update 通知都经过同一把锁，
// 每次写一整行 JSON + 换行并 flush，绝不交错半行。
type rpcWriter struct {
	mu sync.Mutex
	w  *bufio.Writer
}

func newRPCWriter(w io.Writer) *rpcWriter {
	return &rpcWriter{w: bufio.NewWriterSize(w, 64<<10)}
}

// marshalLine 序列化一行 JSON（不转义 HTML，保留 < > & 原样），末尾带 \n。
func marshalLine(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (w *rpcWriter) write(v any) error {
	line, err := marshalLine(v)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.w.Write(line); err != nil {
		return err
	}
	return w.w.Flush()
}

// errLineTooLong 表示单行超过上限：调用方丢弃该行并回报 parse error，
// 读循环继续（不能因为一条坏行断开整个会话）。
var errLineTooLong = errors.New("line exceeds maximum length")

// readBoundedLine 从 r 读取一整行（含换行），超过 max 字节时丢弃剩余内容并返回
// errLineTooLong。返回的行已去掉行尾 \n / \r。
func readBoundedLine(r *bufio.Reader, max int) ([]byte, error) {
	var buf []byte
	tooLong := false
	for {
		frag, err := r.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(frag) > max {
				tooLong = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if tooLong {
			if err != nil && err != io.EOF {
				return nil, err
			}
			return nil, errLineTooLong
		}
		if err != nil {
			if err == io.EOF && len(buf) > 0 {
				return trimLine(buf), nil
			}
			return nil, err
		}
		return trimLine(buf), nil
	}
}

func trimLine(b []byte) []byte {
	b = bytes.TrimSuffix(b, []byte("\n"))
	b = bytes.TrimSuffix(b, []byte("\r"))
	return b
}

// hasID 判断消息是否携带非 null 的 id。
func hasID(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}

// idKey 归一化 JSON-RPC id 供 map 关联：数字按数值归一（41 与 41.0 等价），
// 字符串与数字命名空间隔离。
func idKey(raw json.RawMessage) (string, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return "", false
	}
	if s[0] == '"' {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return "", false
		}
		return "s:" + str, true
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var n json.Number
	if err := dec.Decode(&n); err != nil {
		return "", false
	}
	if i, err := n.Int64(); err == nil {
		return "n:" + strconv.FormatInt(i, 10), true
	}
	if f, err := n.Float64(); err == nil {
		if f == math.Trunc(f) && f >= math.MinInt64 && f <= math.MaxInt64 {
			return "n:" + strconv.FormatInt(int64(f), 10), true
		}
		return "f:" + strconv.FormatFloat(f, 'g', -1, 64), true
	}
	return "r:" + s, true
}

// canonicalIntID 把出站请求的整数 id 变成与 idKey 相同的键。
func canonicalIntID(id int64) string {
	return "n:" + strconv.FormatInt(id, 10)
}

// decodeParams 把 params 反序列化到 dst；空/null 视为空对象。
func decodeParams(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	return dec.Decode(dst)
}
