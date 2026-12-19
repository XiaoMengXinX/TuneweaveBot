package store

import (
	"path/filepath"
	"testing"

	"gorm.io/gorm/logger"
)

func BenchmarkUserSongs(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "songs.db"), logger.Discard)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	for _, stmt := range []string{
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 2000)
		 INSERT INTO song_infos (id, track_id, song_name) SELECT i, i, 'Track ' || i FROM n`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 20000)
		 INSERT INTO song_requests (created_at,user_id,chat_id,song_id,source) SELECT i,1,1,i%2000+1,'link' FROM n`,
	} {
		if err := s.db.Exec(stmt).Error; err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		songs, total, err := s.UserSongs(b.Context(), 1, "", OrderRecent, 20, 0)
		if err != nil || total != 2000 || len(songs) != 20 {
			b.Fatalf("got %d of %d: %v", len(songs), total, err)
		}
	}
}
