package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

func TestInlineProgramCanonicalization(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "cache.db"), logger.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, id := range []string{"123", "456"} {
		if err := st.Save(&store.SongInfo{Provider: fakeProviderName, TrackID: id, SongName: id, FileID: "audio-" + id}); err != nil {
			t.Fatal(err)
		}
	}
	query := &models.InlineQuery{ID: "query", Query: programLink(123)}
	for _, tc := range []struct {
		name     string
		err      error
		wantFile string
	}{
		{"resolved", nil, "audio-456"},
		{"unresolved", provider.ErrNotFound, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var results []struct {
					Type    string                         `json:"type"`
					FileID  string                         `json:"document_file_id"`
					Content models.InputTextMessageContent `json:"input_message_content"`
				}
				if err := json.Unmarshal([]byte(r.FormValue("results")), &results); err != nil || len(results) != 1 {
					t.Errorf("inline results: %v, %v", results, err)
				} else if got := results[0]; got.FileID != tc.wantFile || tc.err != nil && (got.Type != "article" || got.Content.MessageText != query.Query) {
					t.Errorf("unexpected inline result: %+v", got)
				}
				_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			}))
			defer srv.Close()
			tg, err := tgb.New("1:test", tgb.WithServerURL(srv.URL), tgb.WithSkipGetMe())
			if err != nil {
				t.Fatal(err)
			}
			a := newTestApp(tg)
			a.store = st
			p := newFakeProvider()
			p.canonicalizeFn = func(context.Context, provider.Ref) (provider.Ref, error) {
				return provider.Ref{Provider: fakeProviderName, ID: "456"}, tc.err
			}
			setTestProvider(t, a, p)
			ref, _ := fakeMatch(query.Query)
			if err := a.answerInlineMusic(t.Context(), query, *ref); err != nil {
				t.Fatal(err)
			}
		})
	}
}
