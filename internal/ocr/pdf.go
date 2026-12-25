package ocr

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

// ExtractPDF extracts the text layer and OCRs embedded raster images.
func (e *Engine) ExtractPDF(ctx context.Context, data []byte) (Result, error) {
	layer := extractPDFTextLayer(data)
	var ocrParts []string
	engineUsed := ""
	imgs := extractPDFImages(data)
	if len(imgs) >= 6 {
		imgs = imgs[:6]
	}
	for i, img := range imgs {
		if i >= 6 {
			break
		}
		if ctx.Err() != nil {
			break
		}
		media := "image/png"
		if len(img) >= 3 && img[0] == 0xff && img[1] == 0xd8 && img[2] == 0xff {
			media = "image/jpeg"
		}
		res, err := e.ExtractImage(ctx, img, media)
		if err == nil && strings.TrimSpace(res.Text) != "" {
			ocrParts = append(ocrParts, res.Text)
			if engineUsed == "" {
				engineUsed = res.Engine
			}
		}
	}
	var sb strings.Builder
	if layer != "" {
		sb.WriteString(layer)
	}
	if len(ocrParts) > 0 {
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(strings.Join(ocrParts, "\n"))
	}
	text := strings.TrimSpace(sb.String())
	if text == "" {
		return Result{Engine: "pdf-extract"}, errors.New("pdf: no text extracted")
	}
	engine := "pdf-text"
	if len(ocrParts) > 0 {
		if layer != "" {
			engine = "pdf-text+" + engineUsed
		} else {
			engine = "pdf-image:" + engineUsed
		}
	}
	return Result{Text: text, Engine: engine}, nil
}

const (
	maxPDFTextStreams   = 256
	maxPDFTextOut       = 2 << 20
	maxPDFStreamPayload = 256 << 10
)

func extractPDFTextLayer(data []byte) string {
	var out strings.Builder
	pos := 0
	streams := 0
	for {
		if out.Len() > maxPDFTextOut || streams >= maxPDFTextStreams {
			break
		}
		idx := bytes.Index(data[pos:], []byte("stream"))
		if idx < 0 {
			break
		}
		startStream := pos + idx + len("stream")
		dictStart := max(0, pos+idx-4096)
		dict := data[dictStart : pos+idx]
		if startStream < len(data) && data[startStream] == '\r' {
			startStream++
		}
		if startStream < len(data) && data[startStream] == '\n' {
			startStream++
		}
		endRel := bytes.Index(data[startStream:], []byte("endstream"))
		if endRel < 0 {
			break
		}
		payload := data[startStream : startStream+endRel]
		payload = bytes.TrimSuffix(payload, []byte("\r\n"))
		payload = bytes.TrimSuffix(payload, []byte("\n"))
		pos = startStream + endRel + len("endstream")
		streams++
		flate := bytes.Contains(dict, []byte("/FlateDecode")) || (len(payload) > 2 && payload[0] == 0x78)
		decoded := payload
		plain := !flate
		if flate && len(payload) <= maxPDFStreamPayload {
			if zr, err := zlib.NewReader(bytes.NewReader(payload)); err == nil {
				if b, err := io.ReadAll(io.LimitReader(zr, 4<<20)); err == nil {
					decoded = b
					plain = true
				}
				_ = zr.Close()
			}
		}
		if plain && (bytes.Contains(decoded, []byte("BT")) || bytes.Contains(decoded, []byte("Tj")) || bytes.Contains(decoded, []byte("TJ"))) {
			if txt := strings.TrimSpace(extractPDFStrings(decoded)); txt != "" && out.Len() <= maxPDFTextOut {
				if out.Len() > 0 {
					out.WriteByte('\n')
				}
				out.WriteString(txt)
			}
		}
	}
	return decodePDFText(out.String())
}

func extractPDFStrings(b []byte) string {
	var sb strings.Builder
	for i := 0; i < len(b); {
		switch b[i] {
		case '(':
			s, next := readPDFLiteral(b, i)
			sb.WriteString(decodePDFLiteral(s))
			sb.WriteByte(' ')
			i = next
		case '<':
			if i+1 < len(b) && b[i+1] != '<' {
				s, next := readPDFHex(b, i)
				sb.WriteString(decodePDFLiteral(s))
				sb.WriteByte(' ')
				i = next
			} else {
				i += 2
			}
		default:
			if b[i] == 'T' && i+1 < len(b) && (b[i+1] == '*' || b[i+1] == 'd' || b[i+1] == 'D') {
				sb.WriteByte(' ')
			}
			i++
		}
	}
	return strings.Join(strings.Fields(sb.String()), " ")
}

func readPDFLiteral(b []byte, start int) ([]byte, int) {
	var out []byte
	depth := 0
	for i := start; i < len(b); i++ {
		c := b[i]
		if c == '\\' && i+1 < len(b) {
			i++
			esc := b[i]
			switch esc {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case '\r':
				if i+1 < len(b) && b[i+1] == '\n' {
					i++
				}
			case '\n':
			default:
				if esc >= '0' && esc <= '7' {
					v := int(esc - '0')
					for k := 0; k < 2 && i+1 < len(b) && b[i+1] >= '0' && b[i+1] <= '7'; k++ {
						i++
						v = v*8 + int(b[i]-'0')
					}
					out = append(out, byte(v))
				} else {
					out = append(out, esc)
				}
			}
			continue
		}
		if c == '(' {
			depth++
			if depth > 1 {
				out = append(out, c)
			}
			continue
		}
		if c == ')' {
			depth--
			if depth == 0 {
				return out, i + 1
			}
			out = append(out, c)
			continue
		}
		out = append(out, c)
	}
	return out, len(b)
}

func readPDFHex(b []byte, start int) ([]byte, int) {
	var hexDigits []byte
	i := start + 1
	for ; i < len(b) && b[i] != '>'; i++ {
		c := b[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			hexDigits = append(hexDigits, c)
		}
	}
	if len(hexDigits)%2 == 1 {
		hexDigits = append(hexDigits, '0')
	}
	out := make([]byte, len(hexDigits)/2)
	for j := 0; j < len(out); j++ {
		hi := hexVal(hexDigits[j*2])
		lo := hexVal(hexDigits[j*2+1])
		out[j] = hi<<4 | lo
	}
	return out, min(len(b), i+1)
}

func hexVal(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10
	}
	return 0
}

func decodePDFLiteral(b []byte) string {
	if len(b) >= 2 && b[0] == 0xfe && b[1] == 0xff {
		u := make([]uint16, 0, (len(b)-2)/2)
		for i := 2; i+1 < len(b); i += 2 {
			u = append(u, binary.BigEndian.Uint16(b[i:i+2]))
		}
		return string(utf16.Decode(u))
	}
	var sb strings.Builder
	for _, c := range b {
		if c >= 0x20 {
			sb.WriteRune(rune(c))
		}
	}
	return sb.String()
}

func decodePDFText(s string) string {
	return strings.TrimSpace(s)
}

var (
	subtypeImageRe = regexp.MustCompile(`Subtype\s*/Image`)
	widthRe        = regexp.MustCompile(`/Width\s+(\d+)`)
	heightRe       = regexp.MustCompile(`/Height\s+(\d+)`)
	bpcRe          = regexp.MustCompile(`/BitsPerComponent\s+(\d+)`)
)

func extractPDFImages(data []byte) [][]byte {
	var out [][]byte
	seen := map[int]bool{}
	for _, m := range subtypeImageRe.FindAllIndex(data, 32) {
		idx := m[0]
		if idx < 20 || seen[idx] {
			continue
		}
		seen[idx] = true
		dictStart := bytes.LastIndex(data[:idx], []byte("<<"))
		if dictStart < 0 {
			continue
		}
		streamRel := bytes.Index(data[idx:], []byte("stream"))
		if streamRel < 0 || streamRel > 4096 {
			continue
		}
		streamPos := idx + streamRel
		dict := data[dictStart:streamPos]
		if bytes.Contains(dict, []byte("/ImageMask")) {
			continue
		}
		start := streamPos + len("stream")
		if start < len(data) && data[start] == '\r' {
			start++
		}
		if start < len(data) && data[start] == '\n' {
			start++
		}
		endRel := bytes.Index(data[start:], []byte("endstream"))
		if endRel < 0 {
			continue
		}
		payload := data[start : start+endRel]
		payload = bytes.TrimSuffix(payload, []byte("\r\n"))
		payload = bytes.TrimSuffix(payload, []byte("\n"))
		if bytes.Contains(dict, []byte("/DCTDecode")) {
			if len(payload) > 100 {
				out = append(out, append([]byte(nil), payload...))
			}
			continue
		}
		if !bytes.Contains(dict, []byte("/FlateDecode")) {
			continue
		}
		wm := widthRe.FindSubmatch(dict)
		hm := heightRe.FindSubmatch(dict)
		if wm == nil || hm == nil {
			continue
		}
		w, _ := strconv.Atoi(string(wm[1]))
		h, _ := strconv.Atoi(string(hm[1]))
		if w <= 0 || h <= 0 || int64(w)*int64(h) > 20_000_000 {
			continue
		}
		bpc := 8
		if bm := bpcRe.FindSubmatch(dict); bm != nil {
			bpc, _ = strconv.Atoi(string(bm[1]))
		}
		if bpc != 8 {
			continue
		}
		zr, err := zlib.NewReader(bytes.NewReader(payload))
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(zr, 32<<20))
		_ = zr.Close()
		if err != nil {
			continue
		}
		var img image.Image
		switch {
		case bytes.Contains(dict, []byte("/DeviceGray")):
			if len(raw) < w*h {
				continue
			}
			g := image.NewGray(image.Rect(0, 0, w, h))
			copy(g.Pix, raw[:w*h])
			img = g
		case bytes.Contains(dict, []byte("/DeviceRGB")):
			if len(raw) < w*h*3 {
				continue
			}
			rgba := image.NewRGBA(image.Rect(0, 0, w, h))
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					off := (y*w + x) * 3
					rgba.SetRGBA(x, y, color.RGBA{R: raw[off], G: raw[off+1], B: raw[off+2], A: 255})
				}
			}
			img = rgba
		default:
			continue
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			continue
		}
		out = append(out, buf.Bytes())
	}
	return out
}
