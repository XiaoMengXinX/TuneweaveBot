//go:build !(linux || darwin)

package plugin

import "context"

// 其余平台沿用 wazero 默认的线性内存。
func withMemoryAllocator(ctx context.Context) context.Context { return ctx }
