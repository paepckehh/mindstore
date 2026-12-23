package ocr

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"sort"
	"strings"
	"sync"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
	_ "golang.org/x/image/webp"
)

const (
	nativeW = 10
	nativeH = 14
)

type glyphTemplate struct {
	r      rune
	vec    []float32
	aspect float64
}

var (
	templateOnce sync.Once
	templates    []glyphTemplate
)

func buildTemplates() {
	chars := []rune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789.,:;!?-()[]/\\'\"+=_@#%&*<>")
	for _, r := range chars {
		img := image.NewRGBA(image.Rect(0, 0, 24, 24))
		d := font.Drawer{Dst: img, Src: image.Black, Face: basicfont.Face7x13, Dot: fixed.P(2, 15)}
		d.DrawString(string(r))
		mask := imageMask(img)
		crop, w, h, ok := cropMask(mask, 24, 24)
		if !ok || w == 0 || h == 0 {
			continue
		}
		vec := normalizeMask(crop, w, h, nativeW, nativeH)
		templates = append(templates, glyphTemplate{r: r, vec: vec, aspect: float64(w) / float64(h)})
	}
}

func imageMask(img image.Image) []bool {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	out := make([]bool, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.RGBA)
			out[y*w+x] = c.A > 100 && (int(c.R)+int(c.G)+int(c.B)) < 384
		}
	}
	return out
}

func cropMask(mask []bool, w, h int) ([]bool, int, int, bool) {
	minX, minY, maxX, maxY := w, h, -1, -1
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if mask[y*w+x] {
				if x < minX {
					minX = x
				}
				if x > maxX {
					maxX = x
				}
				if y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	if maxX < minX || maxY < minY {
		return nil, 0, 0, false
	}
	cw, ch := maxX-minX+1, maxY-minY+1
	out := make([]bool, cw*ch)
	for y := 0; y < ch; y++ {
		copy(out[y*cw:(y+1)*cw], mask[(minY+y)*w+minX:(minY+y)*w+minX+cw])
	}
	return out, cw, ch, true
}

func normalizeMask(mask []bool, w, h, tw, th int) []float32 {
	out := make([]float32, tw*th)
	for ty := 0; ty < th; ty++ {
		y0 := ty * h / th
		y1 := max(y0+1, (ty+1)*h/th)
		for tx := 0; tx < tw; tx++ {
			x0 := tx * w / tw
			x1 := max(x0+1, (tx+1)*w/tw)
			var sum, n float32
			for y := y0; y < min(y1, h); y++ {
				for x := x0; x < min(x1, w); x++ {
					n++
					if mask[y*w+x] {
						sum++
					}
				}
			}
			if n > 0 {
				out[ty*tw+tx] = sum / n
			}
		}
	}
	return out
}

func otsu(gray []uint8) uint8 {
	var hist [256]int
	for _, v := range gray {
		hist[v]++
	}
	total := len(gray)
	var sum float64
	for i := 0; i < 256; i++ {
		sum += float64(i) * float64(hist[i])
	}
	var sumB, wB float64
	bestVar, bestThresh := -1.0, 128
	for t := 0; t < 256; t++ {
		wB += float64(hist[t])
		if wB == 0 {
			continue
		}
		wF := float64(total) - wB
		if wF == 0 {
			break
		}
		sumB += float64(t) * float64(hist[t])
		mB := sumB / wB
		mF := (sum - sumB) / wF
		v := wB * wF * (mB - mF) * (mB - mF)
		if v > bestVar {
			bestVar = v
			bestThresh = t
		}
	}
	return uint8(bestThresh)
}

func nativeOCR(data []byte) (string, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || int64(w)*int64(h) > 24_000_000 {
		return "", errors.New("native ocr: unsupported image size")
	}
	gray := make([]uint8, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.GrayModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.Gray)
			gray[y*w+x] = c.Y
		}
	}
	th := otsu(gray)
	dark := 0
	for _, v := range gray {
		if v <= th {
			dark++
		}
	}
	inkIsDark := dark <= len(gray)-dark
	ink := make([]bool, len(gray))
	var rowSum = make([]int, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			isDark := gray[y*w+x] <= th
			if isDark == inkIsDark {
				ink[y*w+x] = true
				rowSum[y]++
			}
		}
	}
	templateOnce.Do(buildTemplates)
	type band struct{ y0, y1 int }
	var bands []band
	inBand := false
	startY := 0
	for y := 0; y < h; y++ {
		if rowSum[y] > 0 {
			if !inBand {
				inBand = true
				startY = y
			}
		} else if inBand {
			bands = append(bands, band{startY, y - 1})
			inBand = false
		}
	}
	if inBand {
		bands = append(bands, band{startY, h - 1})
	}
	var lines []string
	for _, bd := range bands {
		bh := bd.y1 - bd.y0 + 1
		if bh < 5 {
			continue
		}
		colSum := make([]int, w)
		for y := bd.y0; y <= bd.y1; y++ {
			for x := 0; x < w; x++ {
				if ink[y*w+x] {
					colSum[x]++
				}
			}
		}
		type seg struct{ x0, x1 int }
		var segs []seg
		inSeg := false
		sx := 0
		for x := 0; x < w; x++ {
			if colSum[x] > 0 {
				if !inSeg {
					inSeg = true
					sx = x
				}
			} else if inSeg {
				segs = append(segs, seg{sx, x - 1})
				inSeg = false
			}
		}
		if inSeg {
			segs = append(segs, seg{sx, w - 1})
		}
		var line strings.Builder
		prevEnd := -1
		spaceGap := max(3, bh/3)
		for _, sg := range segs {
			if prevEnd >= 0 && sg.x0-prevEnd-1 >= spaceGap {
				line.WriteByte(' ')
			}
			prevEnd = sg.x1
			gw, gh := sg.x1-sg.x0+1, bh
			if gw > bh*4 {
				// likely a rule or underline; skip wide noise
				continue
			}
			crop := make([]bool, gw*gh)
			for y := 0; y < gh; y++ {
				for x := 0; x < gw; x++ {
					crop[y*gw+x] = ink[(bd.y0+y)*w+sg.x0+x]
				}
			}
			vec := normalizeMask(crop, gw, gh, nativeW, nativeH)
			bestRune := rune(0)
			bestScore := math.MaxFloat64
			aspect := float64(gw) / float64(gh)
			for _, t := range templates {
				var score float32
				for i := range vec {
					d := vec[i] - t.vec[i]
					if d < 0 {
						d = -d
					}
					score += d
				}
				score = score/float32(len(vec)) + float32(math.Abs(aspect-t.aspect))*0.08
				if float64(score) < bestScore {
					bestScore = float64(score)
					bestRune = t.r
				}
			}
			if bestScore < 0.5 && bestRune != 0 {
				line.WriteRune(bestRune)
			}
		}
		if s := strings.TrimSpace(line.String()); s != "" {
			lines = append(lines, s)
		}
	}
	if len(lines) == 0 {
		return "", errors.New("native ocr: no glyphs detected")
	}
	return strings.Join(lines, "\n"), nil
}

var _ = sort.Strings
