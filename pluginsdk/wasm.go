//go:build wasip1

package pluginsdk

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unsafe"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk/internal/hostlink"
)

// hostCall 执行一次宿主调用，返回写入 resp 的字节数。响应缓冲区由插件分配，
// 宿主在调用期间不回调插件。返回 -2 表示缓冲区不足，所需长度写在 resp 的前 8 字节。
//
//go:wasmimport host call
func hostCall(name unsafe.Pointer, nameLen uint32, req unsafe.Pointer, reqLen uint32, blob unsafe.Pointer, blobLen uint32, resp unsafe.Pointer, respCap uint32) int64

// hostRead 从宿主的流读取字节到 buf，返回读到的字节数，0 表示流结束，负数表示出错。
//
//go:wasmimport host read
func hostRead(stream uint32, buf unsafe.Pointer, bufCap uint32) int32

// pinned 持有宿主正在使用的缓冲区，避免被 GC 回收。
var pinned = map[uint32][]byte{}

//go:wasmexport alloc
func alloc(size uint32) uint32 {
	b := make([]byte, max(size, 1))
	ptr := uint32(uintptr(unsafe.Pointer(&b[0])))
	pinned[ptr] = b
	return ptr
}

//go:wasmexport dealloc
func dealloc(ptr uint32) {
	delete(pinned, ptr)
}

// handleExport 处理一次宿主调用，返回响应的 ptr | len<<32，宿主读取后用 dealloc 释放。
//
//go:wasmexport handle
func handleExport(reqPtr, reqLen, blobPtr, blobLen uint32) uint64 {
	out := handle(pinned[reqPtr][:reqLen], pinned[blobPtr][:blobLen])
	outPtr := alloc(uint32(len(out)))
	copy(pinned[outPtr], out)
	return uint64(outPtr) | uint64(len(out))<<32
}

func init() { hostlink.Current = wasmHost{} }

type wasmHost struct{}

// respCap 是宿主响应的初始缓冲区大小，够用于绝大多数响应。
const respCap = 4 << 10

var errStreamRead = errors.New("pluginsdk: reading response body from host failed")

func (wasmHost) Call(name string, req, blob []byte) ([]byte, error) {
	resp := make([]byte, respCap)
	n := call(name, req, blob, resp)
	if n == -2 {
		// 结果已暂存在宿主，扩容后用 host.take 取回，原调用不会重复执行
		resp = make([]byte, binary.LittleEndian.Uint64(resp))
		n = call("host.take", nil, nil, resp)
	}
	if n < 0 {
		return nil, fmt.Errorf("pluginsdk: host call %q failed", name)
	}
	return resp[:n], nil
}

func call(name string, req, blob, resp []byte) int64 {
	return hostCall(
		unsafe.Pointer(unsafe.StringData(name)), uint32(len(name)),
		unsafe.Pointer(unsafe.SliceData(req)), uint32(len(req)),
		unsafe.Pointer(unsafe.SliceData(blob)), uint32(len(blob)),
		unsafe.Pointer(unsafe.SliceData(resp)), uint32(len(resp)),
	)
}

func (wasmHost) Read(stream uint32, p []byte) (int, error) {
	n := hostRead(stream, unsafe.Pointer(unsafe.SliceData(p)), uint32(len(p)))
	if n < 0 {
		return 0, errStreamRead
	}
	return int(n), nil
}
