package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/XiaoMengXinX/Music163Api-Go/api"
	"github.com/XiaoMengXinX/Music163Api-Go/types"
	"github.com/XiaoMengXinX/Music163Api-Go/utils"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

// searchCooldown 是某个搜索接口触发风控后被跳过的时长。网易云按接口路径分别计数，
// 实测被限的接口静置十几分钟后恢复。
const searchCooldown = 15 * time.Minute

// apiClient 是 Music163Api-Go 的薄封装，HTTP 请求经宿主代理。
type apiClient struct {
	host   *pluginsdk.Context
	musicU string
	level  string
	http   *http.Client
	now    func() time.Time
	// 命中本实例的冷却时间时省去一次KV查询。
	limitedUntil [len(searchEndpoints)]time.Time
}

func newAPIClient(client *http.Client, level string) *apiClient {
	return &apiClient{level: level, http: client, now: time.Now}
}

func (c *apiClient) SetMUSICU(musicU string) {
	c.musicU = musicU
}

// swapMUSICU 换上新凭据并返回原来的。
func (c *apiClient) swapMUSICU(musicU string) string {
	prev := c.musicU
	c.musicU = musicU
	return prev
}

func (c *apiClient) markExpired() error {
	digest := sha256.Sum256([]byte(c.musicU))
	return c.host.KVSet("expired", digest[:])
}

func (c *apiClient) hasMUSICU() bool {
	return c.musicU != ""
}

func (c *apiClient) requestData() utils.RequestData {
	// 登录检查和点歌可能分配到不同实例，只跳过已确认失效的那份凭据。
	if c.hasMUSICU() {
		if expired, found, _ := c.host.KVGet("expired"); found {
			digest := sha256.Sum256([]byte(c.musicU))
			if bytes.Equal(expired, digest[:]) {
				return utils.RequestData{HTTPClient: c.http}
			}
		}
	}
	return c.credentialData()
}

func (c *apiClient) credentialData() utils.RequestData {
	data := utils.RequestData{HTTPClient: c.http}
	if c.musicU != "" {
		data.Cookies = []*http.Cookie{{Name: "MUSIC_U", Value: c.musicU}}
	}
	return data
}

func (c *apiClient) SongDetail(musicID int) (types.SongsDetailData, error) {
	detail, err := api.GetSongDetail(c.requestData(), []int{musicID})
	if err == nil {
		err = c.checkSongCode(api.SongDetailAPI, detail.Code)
	}
	return detail, err
}

type songBatch struct {
	Code   int                    `json:"code"`
	Detail *types.SongsDetailData `json:"/api/v3/song/detail"`
	URL    *types.SongsURLData    `json:"/api/song/enhance/player/url/v1"`
	Lyric  *types.SongLyricData   `json:"/api/song/lyric"`
}

// 直接解码原始响应，避免 Batch.Parse 把子结果转成 map 再重新编码。
func (c *apiClient) songBatch(id int, extra api.BatchAPI) (*songBatch, error) {
	b := api.NewBatch(api.BatchAPI{
		Key:  api.SongDetailAPI,
		Json: api.CreateSongDetailReqJson([]int{id}),
	}, extra)
	if err := b.Do(c.requestData()).Error; err != nil {
		return nil, err
	}
	var result songBatch
	if err := json.Unmarshal([]byte(b.Result), &result); err != nil {
		return nil, err
	}
	if err := c.checkSongCode("batch", result.Code); err != nil {
		return nil, err
	}
	if result.Detail == nil {
		return nil, pluginsdk.Fail(pluginsdk.CodeInternal, "netease batch missing song detail")
	}
	if err := c.checkSongCode(api.SongDetailAPI, result.Detail.Code); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *apiClient) SongDetailAndURL(id int) (types.SongsDetailData, types.SongsURLData, error) {
	result, err := c.songBatch(id, api.BatchAPI{
		Key:  api.SongUrlAPI,
		Json: api.CreateSongURLJson(api.SongURLConfig{Ids: []int{id}, Level: c.level}),
	})
	if err != nil {
		return types.SongsDetailData{}, types.SongsURLData{}, err
	}
	if result.URL == nil {
		return types.SongsDetailData{}, types.SongsURLData{}, pluginsdk.Fail(pluginsdk.CodeInternal, "netease batch missing song URL response")
	}
	url := result.URL
	err = c.checkSongCode(api.SongUrlAPI, url.Code)
	if err == nil && len(url.Data) != 0 {
		err = c.checkSongCode(api.SongUrlAPI, url.Data[0].Code)
	}
	return *result.Detail, *url, err
}

func (c *apiClient) LyricAndDetail(id int) (types.SongLyricData, types.SongsDetailData, error) {
	result, err := c.songBatch(id, api.BatchAPI{
		Key:  api.SongLyricAPI,
		Json: api.CreateSongLyricReqJson(id),
	})
	if err != nil {
		return types.SongLyricData{}, types.SongsDetailData{}, err
	}
	if result.Lyric == nil {
		return types.SongLyricData{}, types.SongsDetailData{}, pluginsdk.Fail(pluginsdk.CodeInternal, "netease batch missing lyric response")
	}
	return *result.Lyric, *result.Detail, c.checkSongCode(api.SongLyricAPI, result.Lyric.Code)
}

func (c *apiClient) checkSongCode(endpoint string, code int) error {
	if (code == 0 && endpoint != "search") || code == 200 {
		return nil
	}
	if code == 301 {
		if c.hasMUSICU() {
			if err := c.markExpired(); err != nil {
				return err
			}
		}
		return pluginsdk.Fail(pluginsdk.CodeAuthRequired, fmt.Sprintf("netease %s (code %d)", endpoint, code))
	}
	if code == 404 && (endpoint == api.SongDetailAPI || endpoint == api.SongLyricAPI) {
		return pluginsdk.Fail(pluginsdk.CodeNotFound, fmt.Sprintf("netease %s (code %d)", endpoint, code))
	}
	// 音源权限和下架信息交给 trackFromSong 处理，保留歌曲元数据。
	if endpoint == api.SongUrlAPI && (code == 403 || code == 404 || code < 0) {
		return nil
	}
	return apiFailure(endpoint, code)
}

type searchEndpoint func(utils.RequestData, api.SearchSongConfig) (items []pluginsdk.TrackSummary, total, code int, err error)

// searchEndpoints 按优先级排列。实测三个接口对同一关键词返回的歌曲与顺序一致，
// 翻页途中换接口不会导致重复或遗漏。
var searchEndpoints = [...]searchEndpoint{
	func(data utils.RequestData, cfg api.SearchSongConfig) ([]pluginsdk.TrackSummary, int, int, error) {
		res, err := api.SearchSong(data, cfg)
		return searchSongDataToSummaries(res), res.Result.SongCount, res.Code, err
	},
	func(data utils.RequestData, cfg api.SearchSongConfig) ([]pluginsdk.TrackSummary, int, int, error) {
		res, err := api.SearchSongGet(data, cfg)
		return searchSongDataToSummaries(res), res.Result.SongCount, res.Code, err
	},
	func(data utils.RequestData, cfg api.SearchSongConfig) ([]pluginsdk.TrackSummary, int, int, error) {
		res, err := api.CloudSearchSong(data, cfg)
		return cloudSearchDataToSummaries(res), res.Result.SongCount, res.Code, err
	},
}

func isRateLimitCode(code int) bool {
	return code == 405 || code == 406 || code == 429
}

func apiFailure(endpoint string, code int) error {
	kind := pluginsdk.CodeInternal
	if isRateLimitCode(code) {
		kind = pluginsdk.CodeRateLimited
	}
	return pluginsdk.Fail(kind, fmt.Sprintf("netease %s (code %d)", endpoint, code))
}

func (c *apiClient) searchAvailable(ctx *pluginsdk.Context, i int, now time.Time) bool {
	if now.Before(c.limitedUntil[i]) {
		return false
	}
	value, found, err := ctx.KVGet(searchCooldownKey(i))
	if err != nil || !found {
		return true
	}
	until, err := strconv.ParseInt(string(value), 10, 64)
	if err != nil || now.UnixMilli() >= until {
		return true
	}
	c.limitedUntil[i] = time.UnixMilli(until)
	return false
}

func searchCooldownKey(i int) string {
	return "search_cooldown_" + strconv.Itoa(i)
}

// SearchSongs 依次尝试各搜索接口，只有遇到风控才换下一个，并让被限的接口冷却一段时间；
// 网络错误与其他错误码直接返回。全部接口都在冷却时仍尝试最后一个接口。
func (c *apiClient) SearchSongs(ctx *pluginsdk.Context, keyword string, limit, offset int) ([]pluginsdk.TrackSummary, int, error) {
	cfg := api.SearchSongConfig{Keyword: keyword, Limit: limit, Offset: offset}
	data := c.requestData()
	var lastErr error
	tried := false
	for i, endpoint := range searchEndpoints {
		last := i == len(searchEndpoints)-1
		if (tried || !last) && !c.searchAvailable(ctx, i, c.now()) {
			continue
		}
		if left, ok := ctx.Remaining(); tried && ok && left < time.Second {
			return nil, 0, lastErr
		}
		tried = true
		items, total, code, err := endpoint(data, cfg)
		if err != nil {
			return nil, 0, err
		}
		if code == 200 {
			return items, total, nil
		}
		lastErr = c.checkSongCode("search", code)
		if !isRateLimitCode(code) {
			return nil, 0, lastErr
		}
		until := c.now().Add(searchCooldown)
		c.limitedUntil[i] = until
		key := searchCooldownKey(i)
		for {
			raw, _, err := ctx.KVGet(key)
			previous, _ := strconv.ParseInt(string(raw), 10, 64)
			if err != nil || previous >= until.UnixMilli() {
				break
			}
			if ok, err := ctx.KVCompareAndSwap(key, raw, []byte(strconv.FormatInt(until.UnixMilli(), 10))); err != nil || ok {
				break
			}
		}
	}
	return nil, 0, lastErr
}

func (c *apiClient) ProgramDetail(programID int) (types.ProgramDetailData, error) {
	return api.GetProgramDetail(c.requestData(), programID)
}

// 扫码登录

const (
	qrExpired = 800
	qrWaiting = 801
	qrScanned = 802
	qrSuccess = 803
)

func (c *apiClient) CreateQRLoginKey() (string, error) {
	result, err := api.GetQrUnikey(utils.RequestData{HTTPClient: c.http})
	if err != nil {
		return "", err
	}
	if result.Unikey == "" {
		return "", fmt.Errorf("获取扫码登录 key 失败（code=%d）", result.Code)
	}
	return result.Unikey, nil
}

func qrLoginContent(unikey string) string {
	return "https://music.163.com/login?codekey=" + unikey
}

// CheckQRLogin 匿名查询扫码状态，成功时返回新的 MUSIC_U。
func (c *apiClient) CheckQRLogin(key string) (status int, nickname, musicU string, err error) {
	result, header, err := api.CheckQrLogin(utils.RequestData{HTTPClient: c.http}, key)
	if err != nil {
		return 0, "", "", err
	}
	switch result.Code {
	case qrExpired:
		return qrExpired, "", "", nil
	case qrWaiting:
		return qrWaiting, "", "", nil
	case qrScanned:
		return qrScanned, result.Nickname, "", nil
	case qrSuccess:
		musicU := extractMUSICU(header)
		if musicU == "" {
			return 0, "", "", fmt.Errorf("登录成功但未从响应中解析到 MUSIC_U")
		}
		return qrSuccess, result.Nickname, musicU, nil
	}
	return 0, "", "", fmt.Errorf("扫码登录返回未知状态 %d", result.Code)
}

func extractMUSICU(header http.Header) string {
	for _, cookie := range header.Values("Set-Cookie") {
		first := strings.SplitN(cookie, ";", 2)[0]
		if name, value, ok := strings.Cut(strings.TrimSpace(first), "="); ok && name == "MUSIC_U" {
			return value
		}
	}
	return ""
}

func (c *apiClient) LoginStatusValid() (bool, error) {
	result, err := api.GetLoginStatus(c.credentialData())
	if err != nil {
		return false, err
	}
	switch result.Code {
	case 200:
		if result.Profile.UserId > 0 {
			return true, nil
		}
		var raw struct{ Profile json.RawMessage }
		if json.Unmarshal([]byte(result.RawJson), &raw) == nil && string(raw.Profile) == "null" {
			return false, nil
		}
		return false, pluginsdk.Fail(pluginsdk.CodeInternal, "网易云未返回有效登录状态")
	case 301:
		return false, nil
	default:
		return false, apiFailure(api.LoginStatusAPI, result.Code)
	}
}
