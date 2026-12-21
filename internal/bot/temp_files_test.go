package bot

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
)

func TestCleanDownloadTemps(t *testing.T) {
	dir := t.TempDir()
	song, err := os.MkdirTemp(dir, "song-")
	if err != nil {
		t.Fatal(err)
	}
	file := func(path string) string {
		t.Helper()
		if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	file(filepath.Join(song, "song.mp3"))
	removed := []string{song, file(filepath.Join(dir, "art-"+rand.Text())), file(filepath.Join(dir, ".download-"+rand.Text()))}
	kept := []string{file(filepath.Join(dir, "song-123")), file(filepath.Join(dir, "art-image")), file(filepath.Join(dir, ".download-user"))}
	for _, name := range []string{"plugin-compiled", "song-backup", "other"} {
		path := filepath.Join(dir, name)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, file(filepath.Join(path, "data")))
	}
	link := filepath.Join(dir, "song-456")
	if err := os.Symlink(filepath.Join(dir, "other"), link); err == nil {
		kept = append(kept, link)
	}
	cleanDownloadTemps(dir, logrus.New())
	for _, path := range removed {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("leftover %q: %v", path, err)
		}
	}
	for _, path := range kept {
		if _, err := os.Lstat(path); err != nil {
			t.Error(err)
		}
	}
}
