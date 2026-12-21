package bot

import (
	"os"
	"path/filepath"
	"regexp"

	"github.com/sirupsen/logrus"
)

// os.MkdirTemp 使用十进制随机数，封面与下载中间文件使用 rand.Text。
var (
	songTempDir   = regexp.MustCompile(`^song-[0-9]{1,10}$`)
	coverTempFile = regexp.MustCompile(`^(art-|\.download-)[A-Z2-7]{26,}$`)
)

func cleanDownloadTemps(dir string, log *logrus.Logger) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Warnf("读取下载临时目录失败: %v", err)
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(dir, name)
		switch {
		case entry.IsDir() && songTempDir.MatchString(name):
			err = os.RemoveAll(path)
		case entry.Type().IsRegular() && coverTempFile.MatchString(name):
			err = os.Remove(path)
		default:
			continue
		}
		if err != nil {
			log.Warnf("清理下载临时文件失败: %v", err)
		}
	}
}
