// Package hostlink 保存插件与宿主之间的调用后端：wasm 构建接到宿主导入函数，
// plugintest 在原生测试中换成假宿主。
package hostlink

// Host 是 ABI 的宿主一侧。
type Host interface {
	// Call 执行一次宿主调用，req 为 JSON 请求，blob 为随请求传递的原始字节，
	// 返回 JSON 响应信封。
	Call(name string, req, blob []byte) ([]byte, error)
	// Read 从宿主的流中读取原始字节，返回 0 表示流结束。
	Read(stream uint32, p []byte) (int, error)
}

// Current 是当前生效的宿主，未设置时宿主能力不可用。
var Current Host

// Handle 是 SDK 处理宿主调用的入口，供 plugintest 像宿主一样调用插件。
var Handle func(input, blob []byte) []byte
