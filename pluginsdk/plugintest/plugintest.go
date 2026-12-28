// Package plugintest 提供原生 go test 中使用的假宿主，让插件逻辑不经 wasm 和
// TuneweaveBot 就能测试。
//
//	func TestSearch(t *testing.T) {
//		host := plugintest.New(t)
//		host.Config = map[string]any{"level": "hires"}
//		host.Transport = roundTripper // 伪造平台接口的响应
//
//		var out struct{ Total int }
//		if err := host.Call("provider.search", map[string]any{"keyword": "x", "limit": 10}, nil, &out); err != nil {
//			t.Fatal(err)
//		}
//	}
//
// 也可以用 pluginsdk.Context 的零值直接调用插件自己的函数，宿主能力同样由假宿主提供。
package plugintest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk/internal/hostlink"
)

// LogEntry 是插件写出的一条日志。
type LogEntry struct {
	Level   string
	Message string
}

// Host 是假宿主。字段可在测试中随时修改。
type Host struct {
	deadline   time.Time
	ProbeMedia func(string) (pluginsdk.MediaProbe, error)
	// Config 是 Context.Config 读到的 [plugins.<name>] 段。
	Config any
	// Transport 处理插件发出的 HTTP 请求与 DownloadToScratch，为 nil 时请求一律失败。
	Transport http.RoundTripper
	// KV 是插件的 KV 存储。
	KV map[string][]byte
	// Logs 是插件写出的日志。
	Logs []LogEntry
	// Media 是已 Close 的媒体写入内容，键为 MediaSink.Ref()。
	Media map[string][]byte

	dir       string
	seq       uint32
	streams   map[uint32]io.ReadCloser
	sinks     map[string]*bytes.Buffer
	downloads []string
}

// New 安装一个假宿主，测试结束时恢复。使用假宿主的测试不能并行。
func New(t testing.TB) *Host {
	h := &Host{
		KV:      map[string][]byte{},
		Media:   map[string][]byte{},
		dir:     t.TempDir(),
		streams: map[uint32]io.ReadCloser{},
		sinks:   map[string]*bytes.Buffer{},
	}
	previous := hostlink.Current
	hostlink.Current = link{h}
	t.Cleanup(func() { h.endCall(); hostlink.Current = previous })
	return h
}

func (h *Host) endCall() {
	for id, body := range h.streams {
		_ = body.Close()
		delete(h.streams, id)
	}
	clear(h.sinks)
	for _, path := range h.downloads {
		_ = os.Remove(path)
	}
	h.downloads = nil
}

// SetDeadline 设置传给插件的宿主调用截止时间。
func (h *Host) SetDeadline(t time.Time) { h.deadline = t }

// Call 像宿主一样调用已 Register 的插件：action 与 payload 见插件开发文档的
// “能力与接口”一节，blob 是随请求传递的原始字节（如识曲音频），结果解码到 out。
// 插件返回的错误是 *pluginsdk.Error。
func (h *Host) Call(action string, payload any, blob []byte, out any) error {
	defer h.endCall()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req := map[string]any{"abi": pluginsdk.ABI, "kv_batch": true, "redact_logs": true, "media_probe": h.ProbeMedia != nil, "action": action, "payload": json.RawMessage(rawPayload)}
	if !h.deadline.IsZero() {
		req["deadline_ms"] = h.deadline.UnixMilli()
	}
	input, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var resp struct {
		OK    bool             `json:"ok"`
		Data  json.RawMessage  `json:"data"`
		Error *pluginsdk.Error `json:"error"`
	}
	if err := json.Unmarshal(hostlink.Handle(input, blob), &resp); err != nil {
		return err
	}
	if !resp.OK {
		return resp.Error
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(resp.Data, out)
}

// hostCall 执行一次插件发来的宿主调用，返回响应数据。
func (h *Host) hostCall(name string, req, blob []byte) (any, error) {
	var in struct {
		Level     string      `json:"level"`
		Message   string      `json:"message"`
		Key       string      `json:"key"`
		Old       []byte      `json:"old"`
		Method    string      `json:"method"`
		URL       string      `json:"url"`
		TimeoutMS int64       `json:"timeout_ms"`
		Headers   http.Header `json:"headers"`
		Stream    uint32      `json:"stream"`
		Ext       string      `json:"ext"`
		Token     string      `json:"token"`
	}
	// media.download 的 headers 是另一种结构，由 download 自行解码
	if name != "media.download" && name != "kv.cas_many" {
		if err := json.Unmarshal(req, &in); err != nil {
			return nil, err
		}
	}
	switch name {
	case "log":
		h.Logs = append(h.Logs, LogEntry{Level: in.Level, Message: in.Message})
		return nil, nil
	case "config.get":
		config := h.Config
		if config == nil {
			config = map[string]any{}
		}
		return map[string]any{"config": config}, nil
	case "kv.get":
		value, found := h.KV[in.Key]
		return map[string]any{"value": value, "found": found}, nil
	case "kv.set":
		h.KV[in.Key] = bytes.Clone(blob)
		return nil, nil
	case "kv.cas_many":
		var changes map[string]pluginsdk.KVChange
		if err := json.Unmarshal(req, &changes); err != nil {
			return nil, err
		}
		for k, v := range changes {
			old, found := h.KV[k]
			if found != (v.Old != nil) || !bytes.Equal(old, v.Old) {
				return false, nil
			}
		}
		for k, v := range changes {
			if v.Value == nil {
				delete(h.KV, k)
			} else {
				h.KV[k] = v.Value
			}
		}
		return true, nil
	case "kv.cas":
		prev, found := h.KV[in.Key]
		if found != (in.Old != nil) || !bytes.Equal(prev, in.Old) {
			return false, nil
		}
		h.KV[in.Key] = bytes.Clone(blob)
		return true, nil
	case "kv.delete":
		delete(h.KV, in.Key)
		return nil, nil
	case "kv.list":
		keys := make([]string, 0, len(h.KV))
		for key := range h.KV {
			keys = append(keys, key)
		}
		return map[string]any{"keys": keys}, nil
	case "http.request":
		resp, err := h.roundTrip(in.Method, in.URL, in.Headers, blob, in.TimeoutMS)
		if err != nil {
			return nil, err
		}
		h.seq++
		h.streams[h.seq] = resp.Body
		return map[string]any{"status": resp.StatusCode, "headers": resp.Header, "stream": h.seq}, nil
	case "stream.close":
		if body, ok := h.streams[in.Stream]; ok {
			delete(h.streams, in.Stream)
			return nil, body.Close()
		}
		return nil, nil
	case "media.open":
		h.seq++
		token := strconv.FormatUint(uint64(h.seq), 10)
		h.sinks[token] = &bytes.Buffer{}
		return map[string]any{"token": token}, nil
	case "media.write":
		sink, ok := h.sinks[in.Token]
		if !ok {
			return nil, errors.New("unknown media token")
		}
		sink.Write(blob)
		return nil, nil
	case "media.close":
		sink, ok := h.sinks[in.Token]
		if !ok {
			return nil, errors.New("unknown media token")
		}
		delete(h.sinks, in.Token)
		h.Media["plugin-media:"+in.Token] = sink.Bytes()
		return nil, nil
	case "media.abort":
		delete(h.sinks, in.Token)
		return nil, nil
	case "media.probe":
		if h.ProbeMedia == nil {
			return nil, errors.New("media probe unavailable")
		}
		return h.ProbeMedia(in.URL)
	case "media.download":
		return h.download(req)
	}
	return nil, fmt.Errorf("unknown host call %q", name)
}

type timedBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b timedBody) Close() error {
	b.cancel()
	return b.ReadCloser.Close()
}

func (h *Host) roundTrip(method, url string, headers http.Header, body []byte, timeoutMS int64) (*http.Response, error) {
	if h.Transport == nil {
		return nil, errors.New("plugintest: Host.Transport is not set")
	}
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for key, values := range headers {
		req.Header[key] = values
	}
	var cancel context.CancelFunc
	if timeoutMS > 0 {
		var ctx context.Context
		ctx, cancel = context.WithTimeout(req.Context(), time.Duration(timeoutMS)*time.Millisecond)
		req = req.WithContext(ctx)
	}
	resp, err := h.Transport.RoundTrip(req)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, err
	}
	if resp.Body == nil {
		resp.Body = http.NoBody
	}
	if cancel != nil {
		resp.Body = timedBody{resp.Body, cancel}
	}
	return resp, nil
}

func (h *Host) download(req []byte) (any, error) {
	var in struct {
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	}
	if err := json.Unmarshal(req, &in); err != nil {
		return nil, err
	}
	headers := http.Header{}
	for key, value := range in.Headers {
		headers.Set(key, value)
	}
	resp, err := h.roundTrip(http.MethodGet, in.URL, headers, nil, 0)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	h.seq++
	path := filepath.Join(h.dir, fmt.Sprintf("download-%d.bin", h.seq))
	file, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	h.downloads = append(h.downloads, path)
	size, err := io.Copy(file, resp.Body)
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": path, "size": size}, nil
}

// link 把假宿主接到 SDK 的宿主调用上。
type link struct{ h *Host }

func (l link) Call(name string, req, blob []byte) ([]byte, error) {
	data, err := l.h.hostCall(name, req, blob)
	if err != nil {
		return json.Marshal(map[string]any{"error": pluginsdk.Error{Code: pluginsdk.CodeInternal, Message: err.Error()}})
	}
	if data == nil {
		data = map[string]any{}
	}
	return json.Marshal(map[string]any{"ok": true, "data": data})
}

func (l link) Read(stream uint32, p []byte) (int, error) {
	body, ok := l.h.streams[stream]
	if !ok {
		return 0, errors.New("unknown stream")
	}
	n, err := io.ReadFull(body, p)
	if n > 0 || err == nil {
		return n, nil
	}
	delete(l.h.streams, stream)
	_ = body.Close()
	if err == io.EOF {
		return 0, nil
	}
	return 0, err
}
