package plugin

import (
	"strings"
	"testing"
)

func BenchmarkHostResponse(b *testing.B) {
	value := map[string]string{"lyrics": strings.Repeat("一段测试歌词\n", 4096)}
	for b.Loop() {
		if _, err := okResponse(value); err != nil {
			b.Fatal(err)
		}
	}
}
