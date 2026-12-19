//go:build linux || darwin

package plugin

import "syscall"

// 按上限保留地址空间，增长时就地提交。len 是线性内存大小，cap 是保留空间。
func reserveMemory(_, max uint64) []byte {
	reserved, err := syscall.Mmap(-1, 0, int(max), syscall.PROT_NONE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		panic("plugin: reserve linear memory: " + err.Error())
	}
	return reserved[:0]
}

// size 总是 WASM 页（64 KiB）的整数倍，因而与系统页对齐。
func growMemory(buf []byte, size uint64) []byte {
	if size > uint64(len(buf)) {
		if err := syscall.Mprotect(buf[len(buf):size], syscall.PROT_READ|syscall.PROT_WRITE); err != nil {
			return nil
		}
	}
	return buf[:size]
}

func releaseMemory(buf []byte) {
	_ = syscall.Munmap(buf[:cap(buf)])
}
