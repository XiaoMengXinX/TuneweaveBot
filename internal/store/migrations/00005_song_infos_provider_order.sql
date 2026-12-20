-- +goose Up
-- 缓存列表按 provider 筛选并按 id 倒序：索引末尾隐含 rowid，同一 provider 内已按 id 排好，
-- 不必沿主键扫描整张表。
CREATE INDEX IF NOT EXISTS `idx_song_infos_live_provider_id` ON `song_infos`(`deleted_at`, `provider`);

-- +goose Down
DROP INDEX IF EXISTS `idx_song_infos_live_provider_id`;
