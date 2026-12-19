package tagging

import (
	"context"
	"image"

	"golang.org/x/image/draw"
)

// CoverSample 用中心方形区域比较方形专辑封面与宽屏缩略图。
type CoverSample [32 * 32 * 3]byte

func SampleCover(ctx context.Context, path string) (*CoverSample, error) {
	var sample CoverSample
	err := readCover(ctx, path, func(img image.Image) {
		b := img.Bounds()
		side := min(b.Dx(), b.Dy())
		start := b.Min.Add(image.Pt((b.Dx()-side)/2, (b.Dy()-side)/2))
		square := image.Rectangle{Min: start, Max: start.Add(image.Pt(side, side))}
		out := image.NewRGBA(image.Rect(0, 0, 32, 32))
		draw.CatmullRom.Scale(out, out.Bounds(), img, square, draw.Src, nil)
		for i := 0; i < len(out.Pix); i += 4 {
			copy(sample[i/4*3:], out.Pix[i:i+3])
		}
	})
	if err != nil {
		return nil, err
	}
	return &sample, nil
}

func (s *CoverSample) MeanDifference(other *CoverSample) float64 {
	total := 0
	for i, x := range s {
		y := other[i]
		total += int(max(x, y) - min(x, y))
	}
	return float64(total) / float64(len(s))
}
