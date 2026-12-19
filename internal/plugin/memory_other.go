//go:build !(linux || darwin)

package plugin

// 其余平台沿用 wazero 的 Go slice 增长方式。
func reserveMemory(initial, _ uint64) []byte { return make([]byte, 0, initial) }

func growMemory(buf []byte, size uint64) []byte {
	if size <= uint64(cap(buf)) {
		return buf[:size]
	}
	return append(buf, make([]byte, size-uint64(len(buf)))...)
}

func releaseMemory([]byte) {}
