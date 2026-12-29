// Package store 管理 SQLite 歌曲缓存
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/pressly/goose/v3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// SongInfo 歌曲缓存，以 (Provider, TrackID) 为缓存键
type SongInfo struct {
	gorm.Model
	Provider     string
	TrackID      string
	ProviderName string
	PageURL      string
	ShareText    string
	SongName     string
	SongArtists  string
	SongAlbum    string
	FileExt      string
	MusicSize    int
	PicSize      int
	EmbPicSize   int
	BitRate      int
	Duration     int
	FileID       string
	ThumbFileID  string
	FromUserID   int64
	FromUserName string
	FromChatID   int64
	FromChatName string
}

func (SongInfo) TableName() string { return "song_infos" }

type Store struct {
	db *gorm.DB
}

func Open(path string, gormLogger logger.Interface) (*Store, error) {
	// 事务以 BEGIN IMMEDIATE 开始：先读后写的事务在升级写锁时遇到并发写入会直接报
	// SQLITE_BUSY，busy_timeout 对这种情况不生效。
	db, err := gorm.Open(sqlite.Open(path+"?_txlock=immediate&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"), &gorm.Config{
		Logger: gormLogger,
	})
	if err != nil {
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}

	// 先检查已有表，避免在结构不符的数据库（如 Music163bot 的旧库）上执行迁移
	if err := validateSchema(db, path, false); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	// goose 只扫描 FS 根目录
	migrations, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return nil, err
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, sqlDB, migrations)
	if err != nil {
		return nil, err
	}
	if _, err := provider.Up(context.Background()); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("数据库迁移失败: %w", err)
	}
	if err := validateSchema(db, path, true); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

func (s *Store) WithContext(ctx context.Context) *Store {
	return &Store{db: s.db.WithContext(ctx)}
}

// GetByRef 按 (provider, track_id) 查询缓存（自动过滤软删除行）
func (s *Store) GetByRef(provider, trackID string) (SongInfo, bool) {
	var songInfo SongInfo
	err := s.db.Where("provider = ? AND track_id = ?", provider, trackID).First(&songInfo).Error
	if err != nil {
		return songInfo, false
	}
	return songInfo, true
}

type SongKey struct {
	Provider string
	TrackID  string
}

// CachedSongs 只查询已有 Telegram 文件的歌曲，供搜索结果标记缓存状态。
func (s *Store) CachedSongs(ctx context.Context, keys []SongKey) map[SongKey]bool {
	if len(keys) == 0 || ctx.Err() != nil {
		return nil
	}
	args := make([]any, 0, 2*len(keys))
	for _, key := range keys {
		args = append(args, key.Provider, key.TrackID)
	}
	// 先遍历搜索结果，再按复合唯一索引查歌。直接用元组 IN 时 SQLite 可能扫描整个平台的缓存。
	values := strings.Repeat("(?,?),", len(keys)-1) + "(?,?)"
	var hits []SongKey
	err := s.db.WithContext(ctx).Raw(`WITH wanted(provider, track_id) AS (VALUES `+values+`)
		SELECT s.provider, s.track_id FROM wanted
		CROSS JOIN song_infos AS s USING (provider, track_id)
		WHERE s.deleted_at IS NULL AND s.file_id <> ''`, args...).Find(&hits).Error
	if err != nil {
		// 查询错误由 GORM 记录，缓存标记缺失不影响展示搜索结果。
		return nil
	}
	cached := make(map[SongKey]bool, len(hits))
	for _, hit := range hits {
		cached[hit] = true
	}
	return cached
}

// 按 (provider, track_id) 更新缓存，同时清除软删除标记
func (s *Store) Save(songInfo *SongInfo) error {
	if songInfo.Provider == "" {
		return fmt.Errorf("保存缓存失败: provider 不能为空")
	}
	if songInfo.TrackID == "" {
		return fmt.Errorf("保存缓存失败: track_id 不能为空")
	}
	return s.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "provider"}, {Name: "track_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"updated_at", "deleted_at", "provider_name", "page_url", "share_text",
			"song_name", "song_artists", "song_album",
			"file_ext", "music_size", "pic_size", "emb_pic_size", "bit_rate", "duration",
			"file_id", "thumb_file_id", "from_user_id", "from_user_name", "from_chat_id", "from_chat_name",
		}),
	}).Create(songInfo).Error
}

func (s *Store) DeleteByRef(provider, trackID string) (name string, ok bool, err error) {
	songInfo, found := s.GetByRef(provider, trackID)
	if !found {
		return "", false, nil
	}
	if err := s.db.Where("provider = ? AND track_id = ?", provider, trackID).Delete(&SongInfo{}).Error; err != nil {
		return "", false, err
	}
	return songInfo.SongName, true, nil
}

// PluginKV 是插件的键值存储行。
type PluginKV struct {
	Plugin    string `gorm:"primaryKey"`
	Key       string `gorm:"primaryKey"`
	Value     []byte
	Secret    bool
	UpdatedAt time.Time
}

func (PluginKV) TableName() string { return "plugin_kv" }

// PluginTransaction 让一次登录广播的所有实例共享同一笔事务。
func (s *Store) PluginTransaction(ctx context.Context, apply func(*Store) error) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return apply(&Store{db: tx}) })
}

func (s *Store) PluginKVGet(plugin, key string) ([]byte, bool, error) {
	var row PluginKV
	err := s.db.Where("plugin = ? AND key = ?", plugin, key).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return row.Value, true, nil
}

func (s *Store) PluginKVSet(plugin, key string, value []byte) error {
	row := PluginKV{Plugin: plugin, Key: key, Value: value, UpdatedAt: time.Now()}
	return s.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "plugin"}, {Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
	}).Create(&row).Error
}

// PluginKVCompareAndSwap 在数据库内比较旧值，防止慢请求覆盖其他实例的新状态。
func (s *Store) PluginKVCompareAndSwap(plugin, key string, old, value []byte) (bool, error) {
	var result *gorm.DB
	if old == nil {
		result = s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&PluginKV{Plugin: plugin, Key: key, Value: value})
	} else {
		result = s.db.Model(&PluginKV{}).Where("plugin = ? AND key = ? AND value = ?", plugin, key, old).Update("value", value)
	}
	return result.RowsAffected == 1, result.Error
}

func (s *Store) PluginKVDelete(plugin, key string) error {
	return s.db.Where("plugin = ? AND key = ?", plugin, key).Delete(&PluginKV{}).Error
}

func (s *Store) PluginKVList(plugin string) ([]string, error) {
	var keys []string
	err := s.db.Model(&PluginKV{}).Where("plugin = ?", plugin).Order("key").Pluck("key", &keys).Error
	return keys, err
}

func (s *Store) Counts(fromUserID, fromChatID int64) (total, byUser, byChat int64) {
	s.db.Model(&SongInfo{}).Count(&total)
	s.db.Model(&SongInfo{}).Where("from_user_id = ?", fromUserID).Count(&byUser)
	s.db.Model(&SongInfo{}).Where("from_chat_id = ?", fromChatID).Count(&byChat)
	return total, byUser, byChat
}
