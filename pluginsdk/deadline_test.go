package pluginsdk_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk/plugintest"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCallDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := plugintest.New(t)
		client := pluginsdk.NewHTTPClient()
		var want time.Time
		requests := 0
		h.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			requests++
			if got, _ := r.Context().Deadline(); !got.Equal(want) {
				t.Fatalf("request deadline = %v, want %v", got, want)
			}
			return &http.Response{StatusCode: 200}, nil
		})
		var deadline time.Time
		pluginsdk.Register(pluginsdk.Plugin{Init: func(c *pluginsdk.Context, _ string) error {
			ctx, cancel := c.CallContext()
			defer cancel()
			if got, _ := ctx.Deadline(); !got.Equal(deadline) {
				t.Fatalf("context deadline = %v, want %v", got, deadline)
			}
			left, ok := c.Remaining()
			if ok == deadline.IsZero() || left != max(0, time.Until(deadline)) {
				t.Fatalf("remaining = %v, %v", left, ok)
			}
			resp, err := client.Get("https://example.org")
			if ok && left == 0 {
				if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					t.Fatalf("expired call = %v, %v", err, ctx.Err())
				}
				return nil
			}
			if err != nil {
				return err
			}
			return resp.Body.Close()
		}})
		for _, tc := range []struct{ call, request, expected time.Duration }{
			{5 * time.Second, 20 * time.Second, 5 * time.Second},
			{5 * time.Second, time.Second, time.Second},
			{-time.Second, 0, 0},
			{0, 0, 0},
		} {
			deadline, want = time.Time{}, time.Time{}
			if tc.call != 0 {
				deadline = time.Now().Add(tc.call)
			}
			if tc.expected != 0 {
				want = time.Now().Add(tc.expected)
			}
			h.SetDeadline(deadline)
			client.Timeout = tc.request
			if err := h.Call("init", nil, nil, nil); err != nil {
				t.Fatal(err)
			}
		}
		if requests != 3 {
			t.Fatalf("requests = %d", requests)
		}
	})
}
