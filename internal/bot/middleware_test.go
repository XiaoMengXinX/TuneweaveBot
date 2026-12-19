package bot

import (
	"context"
	"testing"
	"testing/synctest"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

func TestAsyncHandlerDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(nil)
		pollCtx, stop := context.WithCancel(a.workCtx)
		defer stop()
		release := make(chan struct{})
		handler := func(ctx context.Context, _ *tgb.Bot, _ *models.Update) {
			<-release
			if ctx.Err() != nil {
				t.Error("polling cancellation interrupted handler")
			}
			panic("handler failure")
		}
		tg, err := tgb.New("1:test", tgb.WithSkipGetMe(), tgb.WithNotAsyncHandlers(),
			tgb.WithMiddlewares(a.asyncMiddleware, a.recoverMiddleware), tgb.WithDefaultHandler(handler))
		if err != nil {
			t.Fatal(err)
		}
		tg.ProcessUpdate(pollCtx, &models.Update{})
		stop()
		drained := make(chan struct{})
		go func() {
			a.inflight.Wait()
			close(drained)
		}()
		synctest.Wait()
		select {
		case <-drained:
			t.Error("drained while handler was still running")
		default:
		}
		close(release)
		<-drained
	})
}
