package mediautil

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func makeSyntheticImage(w, h int, c color.RGBA) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((int(c.R) + x/4) % 256),
				G: uint8((int(c.G) + y/4) % 256),
				B: c.B,
				A: 255,
			})
		}
	}
	return img
}

func TestComposeLibraryCoverDimensionsAndLayouts(t *testing.T) {
	backdrop := makeSyntheticImage(1280, 720, color.RGBA{R: 30, G: 60, B: 110, A: 255})
	poster := makeSyntheticImage(300, 450, color.RGBA{R: 180, G: 70, B: 50, A: 255})

	cases := []struct {
		name     string
		posters  int
		backdrop image.Image
		libType  string
	}{
		{name: "empty_gradient", posters: 0, backdrop: nil, libType: "movie"},
		{name: "backdrop_only", posters: 0, backdrop: backdrop, libType: "series"},
		{name: "one_poster", posters: 1, backdrop: nil, libType: "movie"},
		{name: "two_posters", posters: 2, backdrop: backdrop, libType: "series"},
		{name: "three_posters", posters: 3, backdrop: backdrop, libType: "movie"},
		{name: "five_posters", posters: 5, backdrop: backdrop, libType: "other"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var list []image.Image
			for i := 0; i < tc.posters; i++ {
				list = append(list, poster)
			}
			raw, err := ComposeLibraryCover(list, tc.backdrop, tc.libType)
			if err != nil {
				t.Fatalf("ComposeLibraryCover failed: %v", err)
			}
			decoded, err := jpeg.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("expected valid JPEG output: %v", err)
			}
			if decoded.Bounds().Dx() != coverWidth || decoded.Bounds().Dy() != coverHeight {
				t.Fatalf("unexpected dimensions %dx%d, want %dx%d", decoded.Bounds().Dx(), decoded.Bounds().Dy(), coverWidth, coverHeight)
			}
		})
	}
}
