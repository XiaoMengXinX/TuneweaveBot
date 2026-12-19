package plugin

import (
	"sync/atomic"

	"github.com/tetratelabs/wazero/experimental"
)

// 在分配器中统计所有存活实例，查询时无需并发访问正在执行的 WASM 模块。
type memoryAllocator struct {
	total atomic.Int64
}

func (a *memoryAllocator) Allocate(initial, max uint64) experimental.LinearMemory {
	return &linearMemory{buf: reserveMemory(initial, max), total: &a.total}
}

type linearMemory struct {
	buf   []byte
	total *atomic.Int64
}

func (m *linearMemory) Reallocate(size uint64) []byte {
	buf := growMemory(m.buf, size)
	if buf == nil {
		return nil
	}
	m.total.Add(int64(len(buf) - len(m.buf)))
	m.buf = buf
	return buf
}

func (m *linearMemory) Free() {
	releaseMemory(m.buf)
	m.total.Add(-int64(len(m.buf)))
	m.buf = nil
}
