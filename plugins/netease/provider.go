package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"

	marker "github.com/XiaoMengXinX/163KeyMarker"
	"github.com/XiaoMengXinX/Music163Api-Go/types"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

func songURL(id int) string     { return fmt.Sprintf("https://music.163.com/song?id=%d", id) }
func songPageURL(id int) string { return fmt.Sprintf("https://music.163.com/song/%d", id) }
func programURL(id int) string  { return fmt.Sprintf("https://music.163.com/program?id=%d", id) }

func match(text string) *pluginsdk.Ref {
	text = strings.TrimSpace(text)
	if id := positiveID(text); id != 0 {
		return songRef(id)
	}
	return matchLink(text)
}

func songRef(id int) *pluginsdk.Ref {
	return &pluginsdk.Ref{
		Provider:  providerName,
		ID:        strconv.Itoa(id),
		PageURL:   songPageURL(id),
		ShareText: songURL(id),
	}
}

func canonicalize(ref pluginsdk.Ref) (pluginsdk.Ref, error) {
	if ref.Sub != "program" {
		ref.Provider = providerName
		if id := positiveID(ref.ID); id != 0 {
			if ref.PageURL == "" {
				ref.PageURL = songPageURL(id)
			}
			if ref.ShareText == "" {
				ref.ShareText = songURL(id)
			}
		}
		return ref, nil
	}
	programID := positiveID(ref.ID)
	song, err := programSong(programID)
	if err != nil {
		return pluginsdk.Ref{}, err
	}
	data, err := json.Marshal(song)
	if err != nil {
		return pluginsdk.Ref{}, err
	}
	canonical := songRef(song.ID)
	canonical.Sub = strconv.Itoa(programID)
	canonical.URL = ref.URL
	canonical.ResolveData = string(data)
	return *canonical, nil
}

// ResolveData 只传递 song/detail 可能缺少的字段和用于核对的主歌 ID。
type programFields struct {
	ID       int             `json:"id"`
	Name     string          `json:"name,omitempty"`
	Duration int             `json:"duration,omitempty"`
	Album    string          `json:"album,omitempty"`
	Cover    string          `json:"cover,omitempty"`
	Artists  []programArtist `json:"artists,omitempty"`
}

type programArtist struct {
	ID   int    `json:"id,omitempty"`
	Name string `json:"name"`
}

func programSong(programID int) (*programFields, error) {
	if programID == 0 {
		return nil, pluginsdk.Fail(pluginsdk.CodeNotFound, "invalid program id")
	}
	prog, err := client.ProgramDetail(programID)
	if err != nil {
		return nil, err
	}
	p := &prog.Program
	if p.MainSong.ID <= 0 {
		return nil, pluginsdk.Fail(pluginsdk.CodeNotFound, fmt.Sprintf("program %d has no main song", programID))
	}
	song := &programFields{
		ID:       p.MainSong.ID,
		Name:     cmp.Or(p.MainSong.Name, p.Name),
		Duration: p.MainSong.Duration,
		Album:    p.Name,
		Cover:    p.CoverURL,
	}
	for _, a := range p.MainSong.Artists {
		song.Artists = append(song.Artists, programArtist{ID: a.ID, Name: a.Name})
	}
	if len(song.Artists) == 0 && p.Dj.Nickname != "" {
		song.Artists = append(song.Artists, programArtist{Name: p.Dj.Nickname})
	}
	return song, nil
}

func (p *programFields) fill(song *types.SongDetailData) {
	song.Id = cmp.Or(song.Id, p.ID)
	song.Name = cmp.Or(song.Name, p.Name)
	song.Dt = cmp.Or(song.Dt, p.Duration)
	song.Al.Name = cmp.Or(song.Al.Name, p.Album)
	song.Al.PicUrl = cmp.Or(song.Al.PicUrl, p.Cover)
	if !hasArtistNames(song.Ar) {
		song.Ar = nil
		for _, a := range p.Artists {
			song.Ar = append(song.Ar, songArtist{Id: a.ID, Name: a.Name})
		}
	}
}

// 与 types.SongDetailData.Ar 的元素类型保持一致。
type songArtist = struct {
	Id    int           `json:"id"`
	Name  string        `json:"name"`
	Tns   []interface{} `json:"tns"`
	Alias []interface{} `json:"alias"`
}

// 旧宿主会丢弃 ResolveData，只有缺字段时才需要再取节目详情。
func songFromDetail(ref pluginsdk.Ref, detail types.SongsDetailData, needCover bool) (*types.SongDetailData, error) {
	programID := positiveID(ref.Sub)
	var song types.SongDetailData
	if len(detail.Songs) != 0 {
		song = detail.Songs[0]
	} else if programID == 0 {
		return nil, pluginsdk.Fail(pluginsdk.CodeNotFound, "song "+ref.ID)
	}
	if programID == 0 || (song.Name != "" && song.Dt != 0 && song.Al.Name != "" &&
		hasArtistNames(song.Ar) && (!needCover || song.Al.PicUrl != "")) {
		return &song, nil
	}

	id := positiveID(ref.ID)
	fields := new(programFields)
	if ref.ResolveData == "" || json.Unmarshal([]byte(ref.ResolveData), fields) != nil || fields.ID != id {
		var err error
		fields, err = programSong(programID)
		if err != nil {
			return nil, err
		}
		if fields.ID != id {
			return nil, pluginsdk.Fail(pluginsdk.CodeNotFound, "program main song changed")
		}
	}
	fields.fill(&song)
	return &song, nil
}

func hasArtistNames(artists []songArtist) bool {
	for _, a := range artists {
		if a.Name != "" {
			return true
		}
	}
	return false
}

// noAudioReason 把网易云 song/url 的 code 与 fee 转成给用户看的原因。
func noAudioReason(code, fee int) string {
	switch fee {
	case 1:
		return "需要网易云黑胶 VIP"
	case 4:
		return "需要单独购买专辑"
	}
	if code == 404 {
		return "无版权或已下架"
	}
	return fmt.Sprintf("网易云未提供下载地址（code %d）", code)
}

// coverSize 是封面请求的边长上限：网易云原图可达数千像素，CDN 按 param 缩小（不放大）。
const coverSize = "1000y1000"

func coverURL(pic string) string {
	if pic == "" || strings.Contains(pic, "param=") {
		return pic
	}
	sep := "?"
	if strings.Contains(pic, "?") {
		sep = "&"
	}
	return pic + sep + "param=" + coverSize
}

func metadata(ref pluginsdk.Ref) (*pluginsdk.TrackSummary, error) {
	if ref.Sub == "program" {
		fields, err := programSong(positiveID(ref.ID))
		if err != nil {
			return nil, err
		}
		var song types.SongDetailData
		fields.fill(&song)
		ref.Sub = ref.ID
		return songSummary(ref, song), nil
	}
	musicID := positiveID(ref.ID)
	if musicID == 0 {
		return nil, pluginsdk.Fail(pluginsdk.CodeNotFound, "invalid song id "+ref.ID)
	}
	detail, err := client.SongDetail(musicID)
	if err != nil {
		return nil, err
	}
	song, err := songFromDetail(ref, detail, false)
	if err != nil {
		return nil, err
	}
	return songSummary(ref, *song), nil
}

// resolve 在歌曲无可用音源时返回元数据与 *pluginsdk.NoAudio，宿主据此保留元数据。
func resolve(ref pluginsdk.Ref) (*pluginsdk.Track, error) {
	musicID := positiveID(ref.ID)
	if musicID == 0 {
		return nil, pluginsdk.Fail(pluginsdk.CodeNotFound, "invalid song id "+ref.ID)
	}
	detail, urlData, err := client.SongDetailAndURL(musicID)
	if err != nil {
		return nil, err
	}
	song, err := songFromDetail(ref, detail, true)
	if err != nil {
		return nil, err
	}
	return trackFromSong(ref, *song, urlData)
}

func songSummary(ref pluginsdk.Ref, song types.SongDetailData) *pluginsdk.TrackSummary {
	link := songRef(song.Id)
	link.URL = ref.URL
	if programID := positiveID(ref.Sub); programID != 0 {
		link.Sub = ref.Sub
		link.PageURL = programURL(programID)
	}
	return &pluginsdk.TrackSummary{
		Ref:        *link,
		Title:      song.Name,
		Artists:    artistNames(song),
		Album:      song.Al.Name,
		DurationMS: song.Dt,
	}
}

func trackFromSong(ref pluginsdk.Ref, song types.SongDetailData, urlData types.SongsURLData) (*pluginsdk.Track, error) {
	summary := songSummary(ref, song)
	track := &pluginsdk.Track{
		Ref:          pluginsdk.Ref{Provider: providerName, ID: summary.ID, URL: ref.URL},
		Title:        summary.Title,
		Artists:      summary.Artists,
		Album:        summary.Album,
		DurationMS:   summary.DurationMS,
		CoverURL:     coverURL(song.Al.PicUrl),
		PageURL:      summary.PageURL,
		ShareText:    summary.ShareText,
		ProviderName: displayName,
	}
	url := types.SongURLData{Code: urlData.Code}
	if len(urlData.Data) != 0 {
		url = urlData.Data[0]
	}
	if url.FreeTrialInfo != nil {
		return track, &pluginsdk.NoAudio{Code: url.Code, Fee: url.Fee, Reason: "网易云仅提供试听片段"}
	}
	if url.Url == "" {
		return track, &pluginsdk.NoAudio{Code: url.Code, Fee: url.Fee, Reason: noAudioReason(url.Code, url.Fee)}
	}
	track.TagFormat = pluginsdk.TagFormatNetease163Key
	track.TagPayload = marker.CreateMarker(song, url)
	track.Download = pluginsdk.DownloadPolicy{
		HostReplace: map[string]string{
			"m8.": "m7.", "m801.": "m701.", "m804.": "m701.", "m704.": "m701.",
		},
		ForceHTTPS:       true,
		ForceMultiThread: true,
	}
	track.AudioURL = url.Url
	track.Size = int64(url.Size)
	track.MD5 = url.Md5
	track.Ext = extFromURL(url.Url)
	if duration := song.Dt / 1000; duration > 0 {
		track.BitRate = int(8 * track.Size / int64(duration))
	}
	return track, nil
}

func searchSongDataToSummaries(result types.SearchSongData) []pluginsdk.TrackSummary {
	items := make([]pluginsdk.TrackSummary, 0, len(result.Result.Songs))
	for _, song := range result.Result.Songs {
		names := make([]string, 0, len(song.Artists))
		for _, artist := range song.Artists {
			names = append(names, artist.Name)
		}
		items = append(items, pluginsdk.TrackSummary{
			Ref:        *songRef(song.Id),
			Title:      song.Name,
			Artists:    names,
			Album:      song.Album.Name,
			DurationMS: song.Duration,
		})
	}
	return items
}

func cloudSearchDataToSummaries(result types.CloudSearchSongData) []pluginsdk.TrackSummary {
	items := make([]pluginsdk.TrackSummary, 0, len(result.Result.Songs))
	for _, song := range result.Result.Songs {
		items = append(items, *songSummary(pluginsdk.Ref{}, song))
	}
	return items
}

func lyrics(ref pluginsdk.Ref) (*pluginsdk.Lyric, error) {
	if ref.Sub == "program" {
		return nil, pluginsdk.Fail(pluginsdk.CodeUnsupported, "programs have no lyrics")
	}
	musicID := positiveID(ref.ID)
	if musicID == 0 {
		return nil, pluginsdk.Fail(pluginsdk.CodeNotFound, "invalid song id "+ref.ID)
	}
	lyric, detail, err := client.LyricAndDetail(musicID)
	if err != nil {
		return nil, err
	}
	if lyric.Lrc.Lyric == "" || len(detail.Songs) == 0 {
		return nil, pluginsdk.Fail(pluginsdk.CodeNotFound, fmt.Sprintf("lyrics for %d", musicID))
	}
	song := detail.Songs[0]
	return &pluginsdk.Lyric{LRC: lyric.Lrc.Lyric, Title: song.Name, Artists: artistNames(song), Album: song.Al.Name}, nil
}

func artistNames(song types.SongDetailData) []string {
	names := make([]string, 0, len(song.Ar))
	for _, ar := range song.Ar {
		names = append(names, ar.Name)
	}
	return names
}

func extFromURL(rawURL string) string {
	if path.Ext(urlBase(rawURL)) == ".flac" {
		return "flac"
	}
	return "mp3"
}

func urlBase(rawURL string) string {
	if i := strings.IndexByte(rawURL, '?'); i >= 0 {
		rawURL = rawURL[:i]
	}
	if i := strings.IndexByte(rawURL, '#'); i >= 0 {
		rawURL = rawURL[:i]
	}
	return path.Base(rawURL)
}
