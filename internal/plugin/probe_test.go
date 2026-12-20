package plugin

import (
	"encoding/json"
	"testing"
)

func TestMediaProbeScope(t *testing.T) {
	state := instanceState{allowedHosts: []string{"api.example.com"}, mediaProbeHosts: []string{"*.cdn.example.com"}}
	for _, raw := range []string{"https://api.example.com", "http://a.cdn.example.com", "https://a.cdn.example.com:123", "https://user@a.cdn.example.com", "https://cdn.example.com", "https://a.cdn.example.com.evil.example"} {
		req, _ := json.Marshal(map[string]string{"url": raw})
		if _, err := state.dispatch(t.Context(), "media.probe", req, nil); err == nil {
			t.Error("accepted invalid media origin")
		}
	}
	if _, err := state.httpRequest(t.Context(), hostHTTPRequest{URL: "https://a.cdn.example.com"}, nil); err == nil {
		t.Error("probe scope granted general HTTP access")
	}
}
