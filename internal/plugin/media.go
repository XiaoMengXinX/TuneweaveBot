package plugin

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

// maxMediaBytes 是插件单个媒体文件（media.write / media.download）的上限，
// 取 Local Bot API Server 的上传上限：更大的文件 bot 发不出去，落盘只会白占磁盘。
const maxMediaBytes int64 = 2 << 30

// maxOpenMediaSinks 单实例同时打开的写入会话上限。
const maxOpenMediaSinks = 4

// mediaSink 是一次插件媒体写入会话：落盘到临时文件，close 后原地转正。
type mediaSink struct {
	token   string
	ext     string
	tmpPath string
	path    string
	file    *os.File
	written int64
}

func (s *instanceState) mediaOpen(ext string) (string, error) {
	if len(s.mediaSinks) >= maxOpenMediaSinks {
		return "", fmt.Errorf("too many open media sinks")
	}
	ext = sanitizeExt(ext)
	if err := os.MkdirAll(s.mediaDir, 0o755); err != nil {
		return "", err
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw[:])
	base := filepath.Join(s.mediaDir, s.plugin+"-"+token)
	path := base + "." + ext
	f, err := os.Create(base + ".tmp")
	if err != nil {
		return "", err
	}
	if s.mediaSinks == nil {
		s.mediaSinks = map[string]*mediaSink{}
	}
	s.mediaSinks[token] = &mediaSink{
		token:   token,
		ext:     ext,
		tmpPath: base + ".tmp",
		path:    path,
		file:    f,
	}
	return token, nil
}

func (s *instanceState) mediaWrite(token string, chunk []byte) error {
	sink, ok := s.mediaSinks[token]
	if !ok {
		return fmt.Errorf("unknown media token")
	}
	if sink.written+int64(len(chunk)) > maxMediaBytes {
		s.mediaAbort(token)
		return fmt.Errorf("media write exceeds %d bytes", maxMediaBytes)
	}
	n, err := sink.file.Write(chunk)
	sink.written += int64(n)
	return err
}

func (s *instanceState) mediaClose(token string) error {
	sink, ok := s.mediaSinks[token]
	if !ok {
		return fmt.Errorf("unknown media token")
	}
	delete(s.mediaSinks, token)
	if err := sink.file.Close(); err != nil {
		_ = os.Remove(sink.tmpPath)
		return err
	}
	if sink.written == 0 {
		_ = os.Remove(sink.tmpPath)
		return fmt.Errorf("media closed with no data")
	}
	if err := os.Rename(sink.tmpPath, sink.path); err != nil {
		_ = os.Remove(sink.tmpPath)
		return err
	}
	return nil
}

func (s *instanceState) mediaAbort(token string) {
	sink, ok := s.mediaSinks[token]
	if !ok {
		return
	}
	delete(s.mediaSinks, token)
	_ = sink.file.Close()
	_ = os.Remove(sink.tmpPath)
}

// closeMedia 调用结束时清掉所有未完成的写入会话。
func (s *instanceState) closeMedia() {
	for token := range s.mediaSinks {
		s.mediaAbort(token)
	}
}

// sanitizeExt 把扩展名限制为小写字母数字，缺省回落到 bin。
func sanitizeExt(ext string) string {
	out := make([]byte, 0, len(ext))
	for _, c := range []byte(ext) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			out = append(out, c)
		case c >= 'A' && c <= 'Z':
			out = append(out, c+('a'-'A'))
		}
	}
	if len(out) == 0 {
		return "bin"
	}
	return string(out)
}
