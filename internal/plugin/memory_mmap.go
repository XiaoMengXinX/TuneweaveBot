//go:build linux || darwin

package plugin

import (
	"context"
	"syscall"

	"github.com/tetratelabs/wazero/experimental"
)

// withMemoryAllocator 让实例的线性内存由 mmap 提供：先按上限保留地址空间，增长时就地提交，
// 实例销毁时立即归还系统。wazero 默认用 Go slice，增长要整体拷贝，释放要等宿主 GC。
func withMemoryAllocator(ctx context.Context) context.Context {
	return experimental.WithMemoryAllocator(ctx, experimental.MemoryAllocatorFunc(allocateMmap))
}

type mmapMemory struct {
	reserved  []byte // 整段保留的地址空间
	committed uint64 // 已可读写的字节数
}

func allocateMmap(_, max uint64) experimental.LinearMemory {
	reserved, err := syscall.Mmap(-1, 0, int(max), syscall.PROT_NONE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		panic("plugin: reserve linear memory: " + err.Error())
	}
	return &mmapMemory{reserved: reserved}
}

// Reallocate 的 size 总是 wasm 页（64KiB）的整数倍，因而与系统页对齐。
func (m *mmapMemory) Reallocate(size uint64) []byte {
	if size > m.committed {
		if err := syscall.Mprotect(m.reserved[m.committed:size], syscall.PROT_READ|syscall.PROT_WRITE); err != nil {
			return nil
		}
		m.committed = size
	}
	return m.reserved[:size]
}

func (m *mmapMemory) Free() {
	_ = syscall.Munmap(m.reserved)
}
