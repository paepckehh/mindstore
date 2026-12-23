package checkin

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"strings"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"paepcke.de/mindstore/internal/ocr"
	"paepcke.de/mindstore/internal/store"
)

func testImagePNG(t *testing.T, text string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 360, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 360; x++ {
			img.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	d := font.Drawer{Dst: img, Src: image.Black, Face: basicfont.Face7x13, Dot: fixed.P(10, 28)}
	d.DrawString(text)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestProcessMarkdownCompression(t *testing.T) {
	t.Parallel()
	p := New(nil)
	text := strings.Repeat("Ein langer Markdown-Text für die Kompression. ", 60)
	var steps []Step
	res, err := p.Process(context.Background(), store.KindMarkdown, "text/markdown; charset=utf-8", []byte(text), func(s Step) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Encoding != "zstd" || len(res.Data) >= len(text)/2 {
		t.Fatalf("expected zstd compressed markdown: enc=%q len=%d/%d", res.Encoding, len(res.Data), len(text))
	}
	if len(steps) == 0 {
		t.Fatal("no progress steps")
	}
}

func TestProcessImageOCRAndRecompress(t *testing.T) {
	t.Parallel()
	eng := ocr.New(ocr.Config{DisableTesseract: true})
	p := New(eng)
	var steps []Step
	res, err := p.Process(context.Background(), store.KindPlain, "image/png", testImagePNG(t, "HELLO 123"), func(s Step) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	norm := strings.Join(strings.Fields(res.IndexText), " ")
	if !strings.Contains(norm, "HELLO") || !strings.Contains(norm, "123") {
		t.Fatalf("ocr index text: %q", norm)
	}
	if res.Media != "image/png" && res.Media != "image/jpeg" {
		t.Fatalf("unexpected media %q", res.Media)
	}
	if len(steps) < 5 {
		t.Fatalf("expected progress steps, got %d", len(steps))
	}
}

func TestProcessInvalidPDFKeepsOriginal(t *testing.T) {
	t.Parallel()
	p := New(nil)
	raw := []byte("%PDF-1.4 test")
	var steps []Step
	res, err := p.Process(context.Background(), store.KindPDF, "application/pdf", raw, func(s Step) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(res.Data, raw) || res.Media != "application/pdf" {
		t.Fatalf("invalid pdf changed: %d bytes %q", len(res.Data), res.Media)
	}
	_ = steps
}

// buildValidPDF creates a small valid PDF with a text stream and an OpenAction JavaScript entry.
func buildValidPDF(text string) []byte {
	content := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", text)
	objs := []string{
		`<< /Type /Catalog /Pages 2 0 R /OpenAction << /S /JavaScript /JS (app.alert\(1\)) >> >>`,
		`<< /Type /Pages /Kids [3 0 R] /Count 1 >>`,
		`<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>`,
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		`<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>`,
		`<< /Title (Geheim) /Author (Alice) >>`,
	}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for i, o := range objs {
		offsets[i+1] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R /Info 6 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return buf.Bytes()
}

func TestProcessPDFSanitizeAndOptimize(t *testing.T) {
	t.Parallel()
	raw := buildValidPDF("Hallo PDF")
	eng := ocr.New(ocr.Config{DisableTesseract: true})
	p := New(eng)
	res, err := p.Process(context.Background(), store.KindPDF, "application/pdf", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(res.Data, []byte("%PDF-")) {
		t.Fatal("not a pdf result")
	}
	if bytes.Contains(res.Data, []byte("/JavaScript")) || bytes.Contains(res.Data, []byte("/OpenAction")) || bytes.Contains(res.Data, []byte("Geheim")) {
		t.Fatalf("active content or metadata remained in sanitized pdf")
	}
	if !strings.Contains(res.IndexText, "Hallo PDF") {
		t.Fatalf("pdf text not extracted: %q", res.IndexText)
	}
}

func TestRecompressPreservesTransparency(t *testing.T) {
	t.Parallel()
	img := image.NewNRGBA(image.Rect(0, 0, 96, 96))
	rng := rand.New(rand.NewSource(7))
	for y := 0; y < 96; y++ {
		for x := 0; x < 96; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(rng.Intn(256)), G: uint8(rng.Intn(256)), B: uint8(rng.Intn(256)), A: 128})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	p := New(nil)
	res, err := p.Process(context.Background(), store.KindPlain, "image/png", buf.Bytes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Media != "image/png" {
		t.Fatalf("transparent image converted to %s (alpha lost)", res.Media)
	}
	decoded, err := png.Decode(bytes.NewReader(res.Data))
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, a := decoded.At(10, 10).RGBA()
	if a != 0x8080 && a>>8 != 128 {
		t.Fatalf("alpha channel lost: a=%v", a)
	}
}
