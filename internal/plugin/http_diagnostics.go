package plugin

import (
	"context"
	"fmt"
	"net/http/httptrace"
	"regexp"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"
)

var byteRange = regexp.MustCompile(`^bytes=[0-9]+-[0-9]*$`)

type httpConnection struct {
	ready  time.Time
	peer   string
	reused bool
}

// GotConn 可能由传输层异步调用。代理连接的对端是代理，不是源站。
type httpDiagnostics struct {
	start, deadline               time.Time
	conn                          atomic.Pointer[httpConnection]
	headers, readStart, firstBody time.Time
	protocol, requestedRange      string
}

func (d *httpDiagnostics) trace(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			d.conn.Store(&httpConnection{time.Now(), info.Conn.RemoteAddr().String(), info.Reused})
		},
	})
}

func (d *httpDiagnostics) elapsed(end time.Time) time.Duration {
	return end.Sub(d.start).Round(time.Millisecond)
}

// 时间点均相对请求开始，正文首字节指宿主首次读到正文。
func (d *httpDiagnostics) debug(entry *logrus.Entry, host string, end time.Time) {
	if !entry.Logger.IsLevelEnabled(logrus.DebugLevel) {
		return
	}
	msg := host
	if !d.deadline.IsZero() {
		msg += fmt.Sprintf("，预算 %s，剩余 %s", max(0, d.elapsed(d.deadline)), max(0, d.deadline.Sub(end)).Round(time.Millisecond))
	}
	if byteRange.MatchString(d.requestedRange) {
		msg += "，Range=" + d.requestedRange
	}
	if c := d.conn.Load(); c != nil {
		kind := "新建"
		if c.reused {
			kind = "复用"
		}
		msg += fmt.Sprintf("，对端 %s（%s），连接就绪 %s", c.peer, kind, d.elapsed(c.ready))
	}
	if !d.headers.IsZero() {
		msg += fmt.Sprintf("，%s 响应头 %s", d.protocol, d.elapsed(d.headers))
	}
	if !d.readStart.IsZero() {
		msg += fmt.Sprintf("，开始读取 %s", d.elapsed(d.readStart))
		if d.firstBody.IsZero() {
			msg += "，未读到正文"
		} else {
			msg += fmt.Sprintf("，正文首字节 %s", d.elapsed(d.firstBody))
		}
	}
	entry.Debug(msg)
}
