package fetch

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
)

var (
	errTooManyRedirects = errors.New("stopped after 10 redirects")
	errInsecureRedirect = errors.New("下载地址已重定向到非 HTTPS 站点")
	errPrivateAddress   = errors.New("拒绝下载私网地址")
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

// HTTPErrorReason 只记录已知原因，避免把带签名的地址或服务端返回的文本写入日志。
func HTTPErrorReason(err error) string {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err
	}
	for _, cause := range []error{
		context.Canceled, context.DeadlineExceeded, io.ErrUnexpectedEOF, io.EOF,
		ErrTooLarge, errTooManyRedirects, errInsecureRedirect, errPrivateAddress,
	} {
		if errors.Is(err, cause) {
			return cause.Error()
		}
	}
	if status, ok := errors.AsType[statusError](err); ok {
		return status.host + " " + status.Error()
	}
	if dns, ok := errors.AsType[*net.DNSError](err); ok {
		if dns.Timeout() {
			return "DNS timeout"
		}
		return "DNS lookup failed"
	}
	if code, ok := errors.AsType[syscall.Errno](err); ok {
		return code.Error()
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return "TLS certificate verification failed"
	}
	if e, ok := errors.AsType[net.Error](err); ok && e.Timeout() {
		return fmt.Sprintf("network timeout (%T)", e)
	}
	for cause := errors.Unwrap(err); cause != nil; cause = errors.Unwrap(err) {
		err = cause
	}
	return fmt.Sprintf("%T", err)
}
