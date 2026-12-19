-- +goose Up
-- 按用户归并同一首歌的点歌记录，同时从索引读取时间和次数。
DROP INDEX IF EXISTS idx_song_requests_user_created;
CREATE INDEX IF NOT EXISTS idx_song_requests_user_song_time ON song_requests(user_id, song_id, created_at);

-- +goose Down
DROP INDEX IF EXISTS idx_song_requests_user_song_time;
CREATE INDEX IF NOT EXISTS idx_song_requests_user_created ON song_requests(user_id, created_at);
