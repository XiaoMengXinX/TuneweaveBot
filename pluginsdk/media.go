package pluginsdk

import "io"

// MediaSink 把插件产生的音频流式交给宿主落盘，用于需要在插件内解密或转换音频的
// 平台。需要 Manifest.Media。
//
// 写完后 Close，再把 Ref() 填进 Track.AudioURL，宿主就直接使用已落盘的文件。
type MediaSink struct {
	token  string
	closed bool
}

// OpenMedia 向宿主申请一个写入会话，ext 为不含点的扩展名（如 "m4a"）。
func (c *Context) OpenMedia(ext string) (*MediaSink, error) {
	var out struct {
		Token string `json:"token"`
	}
	if err := callHost("media.open", map[string]string{"ext": ext}, nil, &out); err != nil {
		return nil, err
	}
	return &MediaSink{token: out.Token}, nil
}

// Ref 返回填入 Track.AudioURL 的值。
func (m *MediaSink) Ref() string { return "plugin-media:" + m.token }

// Write 追加一块字节。
func (m *MediaSink) Write(p []byte) (int, error) {
	if m.closed {
		return 0, io.ErrClosedPipe
	}
	if len(p) == 0 {
		return 0, nil
	}
	if err := callHost("media.write", map[string]string{"token": m.token}, p, nil); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Close 结束写入。
func (m *MediaSink) Close() error {
	if m.closed {
		return nil
	}
	m.closed = true
	return callHost("media.close", map[string]string{"token": m.token}, nil, nil)
}

// Abort 放弃写入，宿主删除半成品文件。
func (m *MediaSink) Abort() error {
	if m.closed {
		return nil
	}
	m.closed = true
	return callHost("media.abort", map[string]string{"token": m.token}, nil, nil)
}

// DownloadOptions 是 DownloadToScratch 的可选参数。
type DownloadOptions struct {
	Headers map[string]string `json:"headers,omitempty"`
	// Title 与 Album 随下载进度显示在宿主的状态消息中
	Title string `json:"title,omitempty"`
	Album string `json:"album,omitempty"`
}

// DownloadResult 是 DownloadToScratch 的结果。
type DownloadResult struct {
	Path string `json:"path"` // 沙箱内路径，可直接 os.Open
	Size int64  `json:"size"`
}

// DownloadToScratch 由宿主多线程下载 url 到沙箱内可写的 /scratch 目录。文件只在
// 本次调用内有效，调用结束后宿主会删除。需要 Manifest.Media。
func (c *Context) DownloadToScratch(url string, opts DownloadOptions) (*DownloadResult, error) {
	req := struct {
		URL string `json:"url"`
		DownloadOptions
	}{url, opts}
	var out DownloadResult
	if err := callHost("media.download", req, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MediaProbe 包含媒体服务器的状态码和成功响应的前64字节。
type MediaProbe struct {
	Status int    `json:"status"`
	Prefix []byte `json:"prefix"`
}

// ProbeMedia 以下载器的网络策略读取文件头。调用前检查 CanProbeMedia。
func (c *Context) ProbeMedia(url string) (MediaProbe, error) {
	var out MediaProbe
	err := callHost("media.probe", map[string]string{"url": url}, nil, &out)
	return out, err
}
