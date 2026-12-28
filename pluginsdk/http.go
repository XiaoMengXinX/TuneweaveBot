package pluginsdk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk/internal/hostlink"
)

// LogCause 保留宿主脱敏后的 HTTP 错误。旧宿主仅识别固定原因。
func (e *Error) LogCause() error {
	switch strings.ToLower(e.Message) {
	case "context deadline exceeded":
		return context.DeadlineExceeded
	case "context canceled":
		return context.Canceled
	case "unexpected eof":
		return io.ErrUnexpectedEOF
	case "eof":
		return io.EOF
	case "connection reset by peer", "connection refused", "connection timed out",
		"broken pipe", "network is unreachable", "no route to host", "i/o timeout",
		"no such host", "dns timeout", "dns lookup failed", "stopped after 10 redirects",
		"x509: certificate signed by unknown authority", "x509: certificate hostname mismatch",
		"x509: certificate has expired or is not yet valid", "tls certificate verification failed",
		"http 206 响应的 content-range 或 content-length 与请求不符", "server ignored range request",
		"permission denied", "no space left on device", "database is locked":
		return errors.New(e.Message)
	}
	if e.LogSafe {
		return errors.New(e.Message)
	}
	return nil
}

// NewHTTPClient 返回经宿主发出请求的 http.Client，可直接交给依赖 net/http 的
// 第三方库。宿主统一应用代理，只放行 Manifest.HTTPAllowedHosts 中的主机，并拒绝
// 私网地址。响应体按需从宿主流式读取；请求的 context 带截止时间时宿主按它超时。
// 重定向由这个 http.Client 逐跳处理。
func NewHTTPClient() *http.Client {
	return &http.Client{Transport: hostTransport{}}
}

type hostTransport struct{}

func (hostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
	}
	in := struct {
		Method         string      `json:"method"`
		URL            string      `json:"url"`
		Headers        http.Header `json:"headers,omitempty"`
		TimeoutMS      int64       `json:"timeout_ms,omitempty"`
		ReadErrorCodes bool        `json:"read_error_codes"`
	}{Method: req.Method, URL: req.URL.String(), Headers: req.Header, ReadErrorCodes: true}
	deadline, timed := req.Context().Deadline()
	if call, ok := activeCall.Load().Deadline(); ok && (!timed || call.Before(deadline)) {
		deadline, timed = call, true
	}
	if timed {
		// WASM 从阻塞的宿主调用返回时，取消通知可能尚未执行。
		in.TimeoutMS = time.Until(deadline).Milliseconds()
		if in.TimeoutMS <= 0 {
			return nil, context.DeadlineExceeded
		}
	}
	var out struct {
		Status  int         `json:"status"`
		Headers http.Header `json:"headers"`
		Stream  uint32      `json:"stream"`
	}
	if err := callHost("http.request", in, body, &out); err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode:    out.Status,
		Status:        fmt.Sprintf("%d %s", out.Status, http.StatusText(out.Status)),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        out.Headers,
		Body:          &hostStream{id: out.Stream},
		ContentLength: -1,
		Request:       req,
	}, nil
}

// hostStream 从宿主按需读取一个响应体。
type hostStream struct {
	id   uint32
	done bool // 已读到结尾或已关闭，宿主一侧的流已释放
}

func (s *hostStream) Read(p []byte) (int, error) {
	if s.done {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	n, err := hostlink.Current.Read(s.id, p)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		s.done = true
		return 0, io.EOF
	}
	return n, nil
}

func (s *hostStream) Close() error {
	if s.done {
		return nil
	}
	s.done = true
	return callHost("stream.close", map[string]uint32{"stream": s.id}, nil, nil)
}

// host.read 的负返回值。旧宿主及未分类的错误均返回 -1。
func streamReadError(code int32) error {
	switch code {
	case -2:
		return context.DeadlineExceeded
	case -3:
		return context.Canceled
	case -4:
		return io.ErrUnexpectedEOF
	case -5:
		return syscall.ECONNRESET
	default:
		return errors.New("pluginsdk: reading response body from host failed")
	}
}
