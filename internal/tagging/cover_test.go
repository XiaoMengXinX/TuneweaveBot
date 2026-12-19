package tagging

import (
	"image"
	"image/jpeg"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkResizeCover(b *testing.B) {
	path := filepath.Join(b.TempDir(), "cover.jpg")
	f, err := os.Create(path)
	if err != nil {
		b.Fatal(err)
	}
	img := image.NewGray(image.Rect(0, 0, 1500, 1500))
	rng := rand.NewPCG(1, 2)
	for i := range img.Pix {
		img.Pix[i] = byte(rng.Uint64())
	}
	if err := jpeg.Encode(f, img, nil); err != nil {
		b.Fatal(err)
	}
	if err := f.Close(); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := ResizeCover(b.Context(), path); err != nil {
			b.Fatal(err)
		}
	}
}

func TestResizeCover(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cover")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewGray(image.Rect(0, 0, 800, 400))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	if err := jpeg.Encode(f, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	name, err := ResizeCover(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	thumb, err := jpeg.Decode(out)
	if err != nil {
		t.Fatal(err)
	}
	if thumb.Bounds() != image.Rect(0, 0, 320, 320) {
		t.Fatal(thumb.Bounds())
	}
	for y, want := range map[int]bool{40: false, 100: true, 220: true, 280: false} {
		r, _, _, _ := thumb.At(160, y).RGBA()
		if (r > 32767) != want {
			t.Errorf("unexpected pixel at y=%d: %d", y, r)
		}
	}
}
