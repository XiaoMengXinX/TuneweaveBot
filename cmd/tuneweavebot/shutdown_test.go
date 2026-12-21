//go:build !windows

package main

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"
)

// 只给当前测试进程发送信号，逐次确认，避免系统合并连续的相同信号。
func TestShutdownSignals(t *testing.T) {
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	defer self.Release()
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			work, cancelWork := context.WithCancel(t.Context())
			defer cancelWork()
			poll, stop := context.WithCancel(work)
			defer stop()
			unsubscribe := listenForShutdown(stop, cancelWork)
			defer unsubscribe()
			for _, ctx := range []context.Context{poll, work} {
				if ctx.Err() != nil {
					t.Fatal("task canceled before its signal")
				}
				if err := self.Signal(sig); err != nil {
					t.Fatal(err)
				}
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
					t.Fatal("signal did not cancel context")
				}
			}
		})
	}
}
