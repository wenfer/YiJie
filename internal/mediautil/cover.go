package mediautil

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"
	"os"
	"strings"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	coverWidth  = 1280
	coverHeight = 720
)

// DecodeImageFile opens an image file (JPEG/PNG/WebP/GIF) and decodes it.
func DecodeImageFile(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	if img == nil || img.Bounds().Empty() {
		return nil, errors.New("empty image")
	}
	return img, nil
}

// ComposeLibraryCover renders a 1280x720 16:9 JPEG cover from up to 5 posters and an optional backdrop.
func ComposeLibraryCover(posters []image.Image, backdrop image.Image, libType string) ([]byte, error) {
	dst := image.NewRGBA(image.Rect(0, 0, coverWidth, coverHeight))

	bgSrc := backdrop
	if bgSrc == nil && len(posters) > 0 {
		bgSrc = posters[0]
	}

	if bgSrc != nil {
		if len(posters) == 0 {
			scaled := cropScaleCover(bgSrc, coverWidth, coverHeight, draw.CatmullRom)
			copy(dst.Pix, scaled.Pix)
			applyVignette(dst, color.RGBA{R: 10, G: 14, B: 24, A: 255}, 0.14, 0.42)
		} else {
			tiny := cropScaleCover(bgSrc, 160, 90, draw.BiLinear)
			boxBlurRGBA(tiny, 4)
			boxBlurRGBA(tiny, 4)
			draw.CatmullRom.Scale(dst, dst.Bounds(), tiny, tiny.Bounds(), draw.Src, nil)
			applyVignette(dst, color.RGBA{R: 10, G: 14, B: 24, A: 255}, 0.56, 0.82)
		}
	} else {
		fillGradientBg(dst, libType)
	}

	type cardSpec struct {
		idx        int
		cx, cy     int
		w, h       int
		brightness float64
	}
	var cards []cardSpec
	switch {
	case len(posters) >= 5:
		// Draw outer flanks -> mid flanks -> center hero so overlapping cards stack naturally.
		cards = []cardSpec{
			{idx: 3, cx: 120, cy: 382, w: 236, h: 354, brightness: 0.58},
			{idx: 4, cx: 1160, cy: 382, w: 236, h: 354, brightness: 0.58},
			{idx: 1, cx: 350, cy: 372, w: 292, h: 438, brightness: 0.86},
			{idx: 2, cx: 930, cy: 372, w: 292, h: 438, brightness: 0.86},
			{idx: 0, cx: 640, cy: 360, w: 344, h: 516, brightness: 1.0},
		}
	case len(posters) >= 3:
		cards = []cardSpec{
			{idx: 1, cx: 325, cy: 372, w: 292, h: 438, brightness: 0.86},
			{idx: 2, cx: 955, cy: 372, w: 292, h: 438, brightness: 0.86},
			{idx: 0, cx: 640, cy: 360, w: 344, h: 516, brightness: 1.0},
		}
	case len(posters) == 2:
		cards = []cardSpec{
			{idx: 0, cx: 435, cy: 364, w: 320, h: 480, brightness: 0.95},
			{idx: 1, cx: 845, cy: 364, w: 320, h: 480, brightness: 1.0},
		}
	case len(posters) == 1:
		cards = []cardSpec{
			{idx: 0, cx: 640, cy: 360, w: 352, h: 528, brightness: 1.0},
		}
	}

	for _, c := range cards {
		if c.idx < len(posters) && posters[c.idx] != nil {
			drawPosterCard(dst, posters[c.idx], c.cx, c.cy, c.w, c.h, 18, c.brightness)
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 88}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func cropScaleCover(src image.Image, targetW, targetH int, scaler draw.Scaler) *image.RGBA {
	sb := src.Bounds()
	sw := sb.Dx()
	sh := sb.Dy()
	if sw <= 0 || sh <= 0 {
		return image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	}
	targetRatio := float64(targetW) / float64(targetH)
	srcRatio := float64(sw) / float64(sh)

	cropRect := sb
	if srcRatio > targetRatio {
		cropW := int(math.Round(float64(sh) * targetRatio))
		if cropW < 1 {
			cropW = 1
		}
		if cropW > sw {
			cropW = sw
		}
		dx := (sw - cropW) / 2
		cropRect = image.Rect(sb.Min.X+dx, sb.Min.Y, sb.Min.X+dx+cropW, sb.Max.Y)
	} else if srcRatio < targetRatio {
		cropH := int(math.Round(float64(sw) / targetRatio))
		if cropH < 1 {
			cropH = 1
		}
		if cropH > sh {
			cropH = sh
		}
		dy := (sh - cropH) / 2
		cropRect = image.Rect(sb.Min.X, sb.Min.Y+dy, sb.Max.X, sb.Min.Y+dy+cropH)
	}

	out := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	scaler.Scale(out, out.Bounds(), src, cropRect, draw.Src, nil)
	return out
}

func boxBlurRGBA(img *image.RGBA, radius int) {
	if radius <= 0 {
		return
	}
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()
	tmp := make([]uint8, len(img.Pix))
	win := 2*radius + 1

	// Horizontal pass.
	for y := 0; y < h; y++ {
		rowOff := y * img.Stride
		for x := 0; x < w; x++ {
			var sr, sg, sb, sa int
			for k := -radius; k <= radius; k++ {
				sx := x + k
				if sx < 0 {
					sx = 0
				} else if sx >= w {
					sx = w - 1
				}
				i := rowOff + sx*4
				sr += int(img.Pix[i])
				sg += int(img.Pix[i+1])
				sb += int(img.Pix[i+2])
				sa += int(img.Pix[i+3])
			}
			di := rowOff + x*4
			tmp[di] = uint8(sr / win)
			tmp[di+1] = uint8(sg / win)
			tmp[di+2] = uint8(sb / win)
			tmp[di+3] = uint8(sa / win)
		}
	}

	// Vertical pass.
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var sr, sg, sb, sa int
			for k := -radius; k <= radius; k++ {
				sy := y + k
				if sy < 0 {
					sy = 0
				} else if sy >= h {
					sy = h - 1
				}
				i := sy*img.Stride + x*4
				sr += int(tmp[i])
				sg += int(tmp[i+1])
				sb += int(tmp[i+2])
				sa += int(tmp[i+3])
			}
			di := y*img.Stride + x*4
			img.Pix[di] = uint8(sr / win)
			img.Pix[di+1] = uint8(sg / win)
			img.Pix[di+2] = uint8(sb / win)
			img.Pix[di+3] = uint8(sa / win)
		}
	}
}

func fillGradientBg(dst *image.RGBA, libType string) {
	var topLeft, bottomRight color.RGBA
	switch strings.ToLower(strings.TrimSpace(libType)) {
	case "movie":
		topLeft = color.RGBA{R: 22, G: 29, B: 56, A: 255}
		bottomRight = color.RGBA{R: 12, G: 15, B: 28, A: 255}
	case "series":
		topLeft = color.RGBA{R: 16, G: 44, B: 54, A: 255}
		bottomRight = color.RGBA{R: 10, G: 18, B: 26, A: 255}
	default:
		topLeft = color.RGBA{R: 34, G: 36, B: 44, A: 255}
		bottomRight = color.RGBA{R: 15, G: 16, B: 20, A: 255}
	}

	w := dst.Bounds().Dx()
	h := dst.Bounds().Dy()
	for y := 0; y < h; y++ {
		ty := float64(y) / float64(h-1)
		for x := 0; x < w; x++ {
			tx := float64(x) / float64(w-1)
			t := 0.5*tx + 0.5*ty
			i := y*dst.Stride + x*4
			dst.Pix[i] = uint8(float64(topLeft.R)*(1-t) + float64(bottomRight.R)*t)
			dst.Pix[i+1] = uint8(float64(topLeft.G)*(1-t) + float64(bottomRight.G)*t)
			dst.Pix[i+2] = uint8(float64(topLeft.B)*(1-t) + float64(bottomRight.B)*t)
			dst.Pix[i+3] = 255
		}
	}
}

func applyVignette(dst *image.RGBA, tint color.RGBA, minAlpha, maxAlpha float64) {
	w := dst.Bounds().Dx()
	h := dst.Bounds().Dy()
	cx := float64(w) / 2.0
	cy := float64(h) / 2.0
	maxDist := math.Hypot(cx, cy)

	for y := 0; y < h; y++ {
		dy := float64(y) - cy
		for x := 0; x < w; x++ {
			dx := float64(x) - cx
			d := math.Hypot(dx, dy) / maxDist
			a := minAlpha + (maxAlpha-minAlpha)*math.Pow(d, 1.35)
			if a < 0 {
				a = 0
			} else if a > 1 {
				a = 1
			}
			inv := 1 - a
			i := y*dst.Stride + x*4
			dst.Pix[i] = uint8(float64(dst.Pix[i])*inv + float64(tint.R)*a)
			dst.Pix[i+1] = uint8(float64(dst.Pix[i+1])*inv + float64(tint.G)*a)
			dst.Pix[i+2] = uint8(float64(dst.Pix[i+2])*inv + float64(tint.B)*a)
		}
	}
}

func drawPosterCard(dst *image.RGBA, src image.Image, cx, cy, w, h, radius int, brightness float64) {
	card := cropScaleCover(src, w, h, draw.CatmullRom)
	if brightness > 0 && brightness < 1.0 {
		for i := 0; i < len(card.Pix); i += 4 {
			card.Pix[i] = uint8(float64(card.Pix[i]) * brightness)
			card.Pix[i+1] = uint8(float64(card.Pix[i+1]) * brightness)
			card.Pix[i+2] = uint8(float64(card.Pix[i+2]) * brightness)
		}
	}

	left := cx - w/2
	top := cy - h/2

	// Soft concentric drop shadow behind card.
	for step := 5; step >= 0; step-- {
		pad := step * 5
		alpha := 0.055 * float64(6-step) / 6.0
		fillRoundedShadow(dst, left-pad, top+16-pad, w+2*pad, h+2*pad, radius+pad, alpha)
	}

	db := dst.Bounds()
	for y := 0; y < h; y++ {
		dy := top + y
		if dy < db.Min.Y || dy >= db.Max.Y {
			continue
		}
		for x := 0; x < w; x++ {
			dx := left + x
			if dx < db.Min.X || dx >= db.Max.X {
				continue
			}
			dist := roundedSignedDist(x, y, w, h, radius)
			cov := 0.5 - dist
			if cov <= 0 {
				continue
			}
			if cov > 1 {
				cov = 1
			}

			si := y*card.Stride + x*4
			r := float64(card.Pix[si])
			g := float64(card.Pix[si+1])
			b := float64(card.Pix[si+2])

			// Subtle 1px inner highlight rim around card border.
			if dist > -1.4 {
				rim := 0.20 * brightness
				r = r*(1-rim) + 255*rim
				g = g*(1-rim) + 255*rim
				b = b*(1-rim) + 255*rim
			}

			di := dy*dst.Stride + dx*4
			inv := 1 - cov
			dst.Pix[di] = uint8(float64(dst.Pix[di])*inv + r*cov)
			dst.Pix[di+1] = uint8(float64(dst.Pix[di+1])*inv + g*cov)
			dst.Pix[di+2] = uint8(float64(dst.Pix[di+2])*inv + b*cov)
			dst.Pix[di+3] = 255
		}
	}
}

func fillRoundedShadow(dst *image.RGBA, left, top, w, h, radius int, alpha float64) {
	if alpha <= 0 {
		return
	}
	db := dst.Bounds()
	for y := 0; y < h; y++ {
		dy := top + y
		if dy < db.Min.Y || dy >= db.Max.Y {
			continue
		}
		for x := 0; x < w; x++ {
			dx := left + x
			if dx < db.Min.X || dx >= db.Max.X {
				continue
			}
			dist := roundedSignedDist(x, y, w, h, radius)
			if dist >= 0.5 {
				continue
			}
			cov := 0.5 - dist
			if cov > 1 {
				cov = 1
			}
			a := alpha * cov
			inv := 1 - a
			di := dy*dst.Stride + dx*4
			dst.Pix[di] = uint8(float64(dst.Pix[di]) * inv)
			dst.Pix[di+1] = uint8(float64(dst.Pix[di+1]) * inv)
			dst.Pix[di+2] = uint8(float64(dst.Pix[di+2]) * inv)
		}
	}
}

// roundedSignedDist returns signed distance (negative = inside) from pixel center to rounded rect boundary.
func roundedSignedDist(x, y, w, h, r int) float64 {
	px := float64(x) + 0.5
	py := float64(y) + 0.5
	rf := float64(r)

	cx := px
	if cx < rf {
		cx = rf
	} else if cx > float64(w)-rf {
		cx = float64(w) - rf
	}

	cy := py
	if cy < rf {
		cy = rf
	} else if cy > float64(h)-rf {
		cy = float64(h) - rf
	}

	if px >= rf && px <= float64(w)-rf && py >= rf && py <= float64(h)-rf {
		dx := math.Min(px, float64(w)-px)
		dy := math.Min(py, float64(h)-py)
		return -math.Min(dx, dy)
	}
	return math.Hypot(px-cx, py-cy) - rf
}
