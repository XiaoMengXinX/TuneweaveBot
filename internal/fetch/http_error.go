package fetch

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
)

var (
	errInvalidAddress    = errors.New("下载地址无效")
	errMissingHost       = errors.New("下载地址缺少主机名")
	errUnsupportedScheme = errors.New("不支持的下载协议")
	errInvalidRange      = errors.New("HTTP 206 响应的 Content-Range 或 Content-Length 与请求不符")
	errTooManyRedirects  = errors.New("stopped after 10 redirects")
	errInsecureRedirect  = errors.New("下载地址已重定向到非 HTTPS 站点")
	errPrivateAddress    = errors.New("拒绝下载私网地址")
)

// RequestError 保留 errors.Is/As 所需的错误链。Location 解析失败时，
// 即使解开 url.Error，底层错误文本仍可能含有完整的签名地址。
type RequestError struct {
	Host string
	Err  error
}

func (e *RequestError) Error() string {
	return fmt.Sprintf("GET %s: %s", e.Host, HTTPErrorReason(e.Err))
}

func (e *RequestError) Unwrap() error { return e.Err }

type statusError struct {
	code int
	host string
}

func (s statusError) Error() string {
	return fmt.Sprintf("unexpected HTTP status: %d %s", s.code, http.StatusText(s.code))
}

func hasStatus(err error, code int) bool {
	status, ok := errors.AsType[statusError](err)
	return ok && status.code == code
}

func rangeMismatch(resp *http.Response, want string, size int64) error {
	actual := strings.Join(resp.Header.Values("Content-Range"), ", ")
	if actual == "" {
		actual = "<缺失>"
	}
	detail := fmt.Sprintf("预期 %s，实际 %s", want, logging.Field(actual))
	if resp.ContentLength >= 0 && resp.ContentLength != size {
		detail += fmt.Sprintf("，Content-Length 预期 %d，实际 %d", size, resp.ContentLength)
	}
	return fmt.Errorf("%w，%s", errInvalidRange, detail)
}

// HTTPErrorReason 去掉请求地址，保留底层操作、连接端点及错误原因。
func HTTPErrorReason(err error) string {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err
	}
	if path, ok := errors.AsType[*os.PathError](err); ok {
		err = path.Err
	}
	if status, ok := errors.AsType[statusError](err); ok {
		return status.host + " " + status.Error()
	}
	if invalid, ok := errors.AsType[x509.CertificateInvalidError](err); ok && invalid.Reason == x509.Expired {
		return "x509: certificate has expired or is not yet valid"
	}
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return "x509: certificate signed by unknown authority"
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return "x509: certificate hostname mismatch"
	}
	// net/http 把无效的 Location 和解析错误拼进同一个字符串，可能含相对签名路径。
	msg := err.Error()
	for _, marker := range []string{"failed to parse Location header", "malformed HTTP response", "malformed HTTP status code", "malformed HTTP version", "malformed MIME header", "invalid header field", "bad Content-Length", "too many transfer encodings", "unsupported transfer encoding"} {
		if strings.Contains(msg, marker) {
			return marker
		}
	}
	return logging.Field(msg)
}
