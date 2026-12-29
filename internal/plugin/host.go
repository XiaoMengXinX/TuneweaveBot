package plugin

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tetratelabs/wazero/api"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/fetch"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

// instanceState 是一个插件实例可见的宿主能力。
type instanceState struct {
	plugin          string
	config          json.RawMessage
	kv              *store.Store
	allowedHosts    []string
	mediaProbeHosts []string
	maxHTTPBytes    int64
	httpClient      *http.Client
	log             *logrus.Logger

	mediaCapable bool                  // manifest 是否声明 "media" 能力
	mediaDir     string                // 媒体文件落盘目录
	mediaSinks   map[string]*mediaSink // token -> 打开的写入会话
	scratchDir   string                // media.download 落盘目录（宿主路径）
	downloads    []string              // 本次调用中 media.download 落盘的文件
	downloader   *fetch.Downloader

	// streams 是本次调用中尚未读完的 HTTP 响应体，插件经 host.read 按需读取。
	streams    map[uint32]*httpStream
	lastStream uint32

	// pending 暂存一次因缓冲区不足未能写回的响应，等待插件扩容后用 host.take 取走。
	// 每个实例同一时刻只有一个在途 host.call，无需加锁。
	pending  []byte
	callDone <-chan struct{}
}

// endCall 释放一次插件调用期间占用的宿主资源。
func (s *instanceState) endCall() {
	s.pending = nil
	s.callDone = nil
	s.closeMedia()
	for id := range s.streams {
		s.closeStream(id)
	}
	for _, path := range s.downloads {
		_ = os.Remove(path)
	}
	s.downloads = s.downloads[:0]
}

// hostCall 是导入到插件的 host.call 实现。blob 是随请求传递的原始字节，
// 只在本次调用期间有效。
func (r *Runtime) hostCall(ctx context.Context, m api.Module, namePtr, nameLen, reqPtr, reqLen, blobPtr, blobLen, respPtr, respCap uint32) int64 {
	rawState, ok := r.states.Load(m.Name())
	if !ok {
		return -1
	}
	state := rawState.(*instanceState)

	nameBytes, ok := m.Memory().Read(namePtr, nameLen)
	if !ok {
		return -1
	}
	name := string(nameBytes)

	// host.take 取走上一次因缓冲区不足暂存的响应，不重新执行动作，
	// 避免 HTTP 等带副作用的调用被重复执行。
	if name == "host.take" {
		data := state.pending
		state.pending = nil
		return writeResponse(m, state, respPtr, respCap, data)
	}

	reqBytes, ok := m.Memory().Read(reqPtr, reqLen)
	if !ok {
		return -1
	}
	blob, ok := m.Memory().Read(blobPtr, blobLen)
	if !ok {
		return -1
	}

	data, err := state.dispatch(ctx, name, reqBytes, blob)
	if err != nil {
		pe := &pluginError{Code: "internal", Message: err.Error()}
		if name == "http.request" || name == "media.probe" {
			pe.Message = logging.Field(pe.Message)
			pe.LogSafe = true
		}
		data, _ = json.Marshal(response{Error: pe})
	}
	return writeResponse(m, state, respPtr, respCap, data)
}

// hostRead 是导入到插件的 host.read 实现：把流中的字节直接读进插件内存，
// 返回读到的字节数，0 表示流结束，负数表示出错。
func (r *Runtime) hostRead(ctx context.Context, m api.Module, stream, bufPtr, bufCap uint32) int32 {
	rawState, ok := r.states.Load(m.Name())
	if !ok {
		return -1
	}
	state := rawState.(*instanceState)
	buf, ok := m.Memory().Read(bufPtr, bufCap)
	if !ok {
		return -1
	}
	return state.readResult(ctx, stream, buf)
}

// 旧插件只识别 -1。新版 SDK 可请求常见读取错误的固定代码，避免传递含地址的错误文本。
func (s *instanceState) readResult(ctx context.Context, id uint32, buf []byte) int32 {
	stream := s.streams[id]
	n, err := s.readStream(ctx, id, buf)
	if err == nil {
		return int32(n)
	}
	if stream != nil && stream.readErrorCodes {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return -2
		case errors.Is(err, context.Canceled):
			return -3
		case errors.Is(err, io.ErrUnexpectedEOF):
			return -4
		case errors.Is(err, syscall.ECONNRESET):
			return -5
		}
	}
	return -1
}

func writeResponse(m api.Module, state *instanceState, respPtr, respCap uint32, data []byte) int64 {
	if uint32(len(data)) > respCap {
		// 缓冲区不足：暂存结果并回传所需长度，等插件扩容后用 host.take 取走
		state.pending = data
		if respCap >= 8 {
			var need [8]byte
			binary.LittleEndian.PutUint64(need[:], uint64(len(data)))
			m.Memory().Write(respPtr, need[:])
		}
		return -2
	}
	state.pending = nil
	if !m.Memory().Write(respPtr, data) {
		return -1
	}
	return int64(len(data))
}

func (s *instanceState) dispatch(ctx context.Context, name string, req, blob []byte) ([]byte, error) {
	if s.kv == nil && strings.HasPrefix(name, "kv.") {
		return nil, errors.New("KV requires a validated plugin manifest")
	}
	var in struct {
		Level   string `json:"level"`
		URL     string `json:"url"`
		Message string `json:"message"`
		Key     string `json:"key"`
		Old     []byte `json:"old"`
		Stream  uint32 `json:"stream"`
		Ext     string `json:"ext"`
		Token   string `json:"token"`
	}
	switch name {
	case "kv.cas_many":
		var changes map[string]struct{ Old, Value []byte }
		if err := json.Unmarshal(req, &changes); err != nil {
			return nil, err
		}
		swapped := false
		err := s.kv.PluginTransaction(ctx, func(tx *store.Store) error {
			for key, change := range changes {
				value, found, err := tx.PluginKVGet(s.plugin, key)
				if err != nil {
					return err
				}
				if found != (change.Old != nil) || !bytes.Equal(value, change.Old) {
					return nil
				}
			}
			for key, change := range changes {
				if (change.Old == nil) == (change.Value == nil) && bytes.Equal(change.Old, change.Value) {
					continue
				}
				if change.Value == nil {
					if err := tx.PluginKVDelete(s.plugin, key); err != nil {
						return err
					}
				} else if err := tx.PluginKVSet(s.plugin, key, change.Value); err != nil {
					return err
				}
			}
			swapped = true
			return nil
		})
		if err != nil {
			return nil, err
		}
		return okResponse(swapped)
	case "http.request":
		var in hostHTTPRequest
		if err := json.Unmarshal(req, &in); err != nil {
			return nil, err
		}
		out, err := s.httpRequest(ctx, in, blob)
		if err != nil {
			return nil, err
		}
		return okResponse(out)
	case "media.download":
		var in mediaDownloadRequest
		if err := json.Unmarshal(req, &in); err != nil {
			return nil, err
		}
		out, err := s.mediaDownload(ctx, in)
		if err != nil {
			return nil, err
		}
		return okResponse(out)
	}
	if err := json.Unmarshal(req, &in); err != nil {
		return nil, err
	}

	switch name {
	case "log":
		s.logf(ctx, in.Level, in.Message)
		return okResponse(struct{}{})

	case "stream.close":
		s.closeStream(in.Stream)
		return okResponse(struct{}{})

	case "kv.get":
		value, found, err := s.kv.PluginKVGet(s.plugin, in.Key)
		if err != nil {
			return nil, err
		}
		return okResponse(map[string]any{"value": value, "found": found})

	case "kv.set":
		if err := s.kv.PluginKVSet(s.plugin, in.Key, bytes.Clone(blob)); err != nil {
			return nil, err
		}
		return okResponse(struct{}{})

	case "kv.cas":
		swapped, err := s.kv.PluginKVCompareAndSwap(s.plugin, in.Key, in.Old, bytes.Clone(blob))
		if err != nil {
			return nil, err
		}
		return okResponse(swapped)
	case "kv.delete":
		if err := s.kv.PluginKVDelete(s.plugin, in.Key); err != nil {
			return nil, err
		}
		return okResponse(struct{}{})

	case "kv.list":
		keys, err := s.kv.PluginKVList(s.plugin)
		if err != nil {
			return nil, err
		}
		return okResponse(map[string]any{"keys": keys})

	case "media.probe":
		u, err := url.Parse(in.URL)
		if err != nil || !s.mediaProbeAllowed(u) {
			return nil, errors.New("media probe URL not allowed")
		}
		start := time.Now()
		host := u.Host
		entry := s.logger(ctx)
		status, prefix, err := s.downloader.ProbeMedia(ctx, in.URL, s.mediaProbeAllowed, func(next string) {
			entry.Debugf("媒体探测重定向 %s → %s", host, next)
			host = next
		})
		elapsed := time.Since(start).Round(time.Millisecond)
		if err != nil {
			reason := fetch.HTTPErrorReason(err)
			entry.Warnf("GET %s 媒体探测失败：%s (%s)", host, reason, elapsed)
			return nil, errors.New(reason)
		}
		if status != http.StatusOK && status != http.StatusPartialContent {
			entry.Warnf("GET %s 媒体探测返回 HTTP %d (%s)", host, status, elapsed)
		} else {
			entry.Debugf("GET %s 媒体探测返回 HTTP %d (%s)", host, status, elapsed)
		}
		return okResponse(map[string]any{"status": status, "prefix": prefix})

	case "config.get":
		config := s.config
		if len(config) == 0 {
			config = json.RawMessage(`{}`)
		}
		return okResponse(map[string]any{"config": config})

	case "media.open", "media.write", "media.close", "media.abort":
		if !s.mediaCapable {
			return nil, fmt.Errorf("plugin %s lacks media capability", s.plugin)
		}
		switch name {
		case "media.open":
			token, err := s.mediaOpen(in.Ext)
			if err != nil {
				return nil, err
			}
			return okResponse(map[string]any{"token": token})
		case "media.write":
			if err := s.mediaWrite(in.Token, blob); err != nil {
				return nil, err
			}
		case "media.close":
			if err := s.mediaClose(in.Token); err != nil {
				return nil, err
			}
		case "media.abort":
			s.mediaAbort(in.Token)
		}
		return okResponse(struct{}{})

	default:
		return nil, fmt.Errorf("unknown host call %q", name)
	}
}

func okResponse(data any) ([]byte, error) {
	return json.Marshal(response{OK: true, Data: data})
}

func (s *instanceState) logger(ctx context.Context) *logrus.Entry {
	return s.log.WithContext(ctx).WithField("plugin", s.plugin)
}

func (s *instanceState) logf(ctx context.Context, level, message string) {
	entry := s.logger(ctx)
	switch strings.ToLower(level) {
	case "debug":
		entry.Debug(message)
	case "warn", "warning":
		entry.Warn(message)
	case "error":
		entry.Error(message)
	default:
		entry.Info(message)
	}
}

// logURL 去掉 query 与 fragment 后用于日志，避免记录 token 等参数。
func logURL(u *url.URL) string {
	return u.Scheme + "://" + u.Host + u.Path
}

type hostHTTPRequest struct {
	Method         string              `json:"method"`
	URL            string              `json:"url"`
	Headers        map[string][]string `json:"headers,omitempty"`
	TimeoutMS      int                 `json:"timeout_ms,omitempty"`
	ReadErrorCodes bool                `json:"read_error_codes,omitempty"`
}

type hostHTTPResponse struct {
	Status  int                 `json:"status"`
	Headers map[string][]string `json:"headers,omitempty"`
	Stream  uint32              `json:"stream"`
}

// httpStream 是一个尚未读完的 HTTP 响应体。
type httpStream struct {
	body           io.ReadCloser
	cancel         context.CancelFunc
	read           int64
	method         string
	host           string
	diag           *httpDiagnostics
	status         int
	length         int64
	readErr        error
	readErrorCodes bool
}

// httpRequest 发出请求并返回状态与响应头，响应体留在宿主，由插件经 host.read 读取。
func (s *instanceState) httpRequest(ctx context.Context, in hostHTTPRequest, body []byte) (*hostHTTPResponse, error) {
	u, err := url.Parse(in.URL)
	if err != nil {
		return nil, errors.New("invalid url")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if !hostAllowed(u.Hostname(), s.allowedHosts) {
		return nil, fmt.Errorf("host %q not allowed for plugin %s", u.Hostname(), s.plugin)
	}

	method := in.Method
	if method == "" {
		method = http.MethodGet
	}
	// 请求与响应体的读取共用一个 ctx，流关闭时取消
	var cancel context.CancelFunc
	if in.TimeoutMS > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(in.TimeoutMS)*time.Millisecond)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	// 传输层可能在本次宿主调用返回后继续发送请求体，那时插件内存已可复用，所以复制一份
	req, err := http.NewRequestWithContext(ctx, method, in.URL, bytes.NewReader(bytes.Clone(body)))
	if err != nil {
		cancel()
		return nil, err
	}
	for key, values := range in.Headers {
		if strings.EqualFold(key, "Host") || strings.EqualFold(key, "Content-Length") {
			continue
		}
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}

	deadline, _ := ctx.Deadline()
	diag := &httpDiagnostics{start: time.Now(), deadline: deadline}
	if s.log.IsLevelEnabled(logrus.DebugLevel) {
		diag.requestedRange = req.Header.Get("Range")
		req = req.WithContext(diag.trace(ctx))
	}
	resp, err := s.httpClient.Do(req)
	at := time.Now()
	if err != nil {
		cancel()
		// 插件也可能记录返回的错误，异常重定向的原文可能包含签名地址。
		reason := fetch.HTTPErrorReason(err)
		entry := s.logger(ctx)
		entry.Warnf("%s %s 请求失败：%s (%s)", req.Method, u.Host, reason, diag.elapsed(at))
		diag.debug(entry, u.Host, at)
		return nil, errors.New(reason)
	}
	diag.headers, diag.protocol = at, resp.Proto
	if resp.StatusCode >= http.StatusBadRequest {
		entry := s.logger(ctx)
		entry.Warnf("%s %s 返回 HTTP %d (%s)", req.Method, u.Host, resp.StatusCode, diag.elapsed(at))
		diag.debug(entry, u.Host, at)
	} else {
		s.logger(ctx).Debugf("%s %s → %d (%s)", req.Method, u.Host, resp.StatusCode, diag.elapsed(at))
	}

	if s.streams == nil {
		s.streams = map[uint32]*httpStream{}
	}
	s.lastStream++
	s.streams[s.lastStream] = &httpStream{
		body: resp.Body, cancel: cancel, diag: diag, readErrorCodes: in.ReadErrorCodes,
		method: req.Method, host: u.Host, status: resp.StatusCode, length: resp.ContentLength,
	}
	return &hostHTTPResponse{Status: resp.StatusCode, Headers: resp.Header, Stream: s.lastStream}, nil
}

// readStream 把响应体读进 buf，读到结尾时返回 0 并释放流。
// 单个响应体累计超过 maxHTTPBytes 时报错。
func (s *instanceState) readStream(ctx context.Context, id uint32, buf []byte) (int, error) {
	stream, ok := s.streams[id]
	if !ok {
		return 0, fmt.Errorf("unknown stream %d", id)
	}
	var reason, wait string
	for stream.readErr == nil {
		readAt := time.Now()
		if stream.diag.readStart.IsZero() {
			stream.diag.readStart = readAt
		}
		n, err := stream.body.Read(buf)
		if n == 0 && errors.Is(err, context.DeadlineExceeded) {
			// 只计阻塞在 Read 的时间，排除插件处理上一块数据的耗时。
			stage := "末次读取等待"
			if stream.read == 0 {
				stage = "等待正文首字节"
			}
			wait = fmt.Sprintf("%s %s, 共 ", stage, time.Since(readAt).Round(time.Millisecond))
		}
		if n > 0 && stream.read == 0 {
			stream.diag.firstBody = time.Now()
		}
		stream.read += int64(n)
		stream.readErr = err
		if stream.read > s.maxHTTPBytes {
			stream.readErr = fmt.Errorf("response exceeds %d bytes", s.maxHTTPBytes)
			reason = stream.readErr.Error()
			break
		}
		// host.read 一次只能返回字节数或错误，保留同一次 Read 的尾部错误。
		if n > 0 {
			return n, nil
		}
	}
	end := time.Now()
	s.closeStream(id)
	if stream.readErr == io.EOF {
		return 0, nil
	}
	if reason == "" {
		reason = bodyReadReason(stream.readErr)
	}
	size := fmt.Sprintf("%dB", stream.read)
	if stream.length >= 0 {
		size = fmt.Sprintf("%d/%dB", stream.read, stream.length)
	}
	entry := s.logger(ctx)
	entry.Warnf("%s %s 读取响应体失败：%s (HTTP %d, %s, %s%s)",
		stream.method, stream.host, reason, stream.status, size, wait, stream.diag.elapsed(end))
	stream.diag.debug(entry, stream.host, end)
	return 0, stream.readErr
}

// 读取器可能直接用服务端正文构造错误。网络错误和标准流错误保留 Go 原因。
func bodyReadReason(err error) string {
	if _, ok := errors.AsType[net.Error](err); ok {
		return fetch.HTTPErrorReason(err)
	}
	if code, ok := errors.AsType[syscall.Errno](err); ok {
		return code.Error()
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, io.ErrUnexpectedEOF, io.ErrClosedPipe, http.ErrBodyReadAfterClose, net.ErrClosed} {
		if errors.Is(err, cause) {
			return cause.Error()
		}
	}
	for _, prefix := range []string{"http:", "http2:", "gzip:", "flate:", "malformed MIME header", "invalid byte in chunk length", "chunked line ends with bare LF"} {
		if strings.HasPrefix(err.Error(), prefix) {
			return fetch.HTTPErrorReason(err)
		}
	}
	return "响应流异常"
}

func (s *instanceState) closeStream(id uint32) {
	stream, ok := s.streams[id]
	if !ok {
		return
	}
	delete(s.streams, id)
	_ = stream.body.Close()
	stream.cancel()
}

func (s *instanceState) mediaProbeAllowed(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && u.Host == u.Hostname() && hostAllowed(u.Hostname(), s.mediaProbeHosts)
}

func hostAllowed(host string, allowed []string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	// 空白名单拒绝所有：插件必须显式声明可访问的主机，探测阶段也因此被禁止 HTTP
	if len(allowed) == 0 {
		return false
	}
	for _, pattern := range allowed {
		pattern = strings.ToLower(strings.TrimSpace(pattern))
		if pattern == host {
			return true
		}
		if strings.HasPrefix(pattern, "*.") && strings.HasSuffix(host, pattern[1:]) {
			return true
		}
	}
	return false
}
