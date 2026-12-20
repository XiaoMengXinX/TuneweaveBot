package plugin

import (
	"encoding/json"
	"testing"
)

func TestBatchKV(t *testing.T) {
	st := youtubeStore(t)
	state := instanceState{kv: st, plugin: "first"}
	type change struct{ Old, Value []byte }
	swap := func(changes map[string]change, want bool) {
		t.Helper()
		req, _ := json.Marshal(changes)
		data, err := state.dispatch(t.Context(), "kv.cas_many", req, nil)
		var resp response
		if err != nil || json.Unmarshal(data, &resp) != nil || !resp.OK || resp.Data != want {
			t.Fatalf("expected swap=%t, err=%v", want, err)
		}
	}
	check := func(plugin, key string, found bool, want string) {
		t.Helper()
		v, ok, err := st.PluginKVGet(plugin, key)
		if err != nil || ok != found || string(v) != want {
			t.Fatalf("unexpected state for %s/%s", plugin, key)
		}
	}
	old := []byte("old")
	swap(map[string]change{"session": {nil, old}, "marker": {nil, []byte{}}}, true)
	swap(map[string]change{"session": {old, []byte("wrong")}, "marker": {nil, nil}}, false)
	check("first", "session", true, "old")
	check("first", "marker", true, "")
	state.plugin = "second"
	swap(map[string]change{"session": {nil, old}}, true)
	state.plugin = "first"
	swap(map[string]change{"session": {old, []byte("new")}, "marker": {[]byte{}, nil}}, true)
	check("first", "marker", false, "")
	check("first", "session", true, "new")
	check("second", "session", true, "old")
}
