package ocr

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"strings"
	"testing"
)

func makePDFWithText(text string) []byte {
	content := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", text)
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write([]byte(content))
	_ = zw.Close()
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n2 0 obj\n<< /Type /Page /Parent 1 0 R /Contents 3 0 R >>\nendobj\n3 0 obj\n<< /Length ")
	fmt.Fprintf(&pdf, "%d", z.Len())
	pdf.WriteString(" /Filter /FlateDecode >>\nstream\n")
	pdf.Write(z.Bytes())
	pdf.WriteString("\nendstream\nendobj\n")
	pdf.WriteString("%%EOF\n")
	return pdf.Bytes()
}

func TestExtractPDFTextAndEmbeddedImage(t *testing.T) {
	t.Parallel()
	eng := New(Config{DisableTesseract: true})
	res, err := eng.ExtractPDF(context.Background(), makePDFWithText("Hello PDF World"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "Hello PDF World") || !strings.Contains(res.Engine, "pdf-text") {
		t.Fatalf("pdf text extraction: %+v", res)
	}
	// Build a scanned-style PDF containing a FlateDecode grayscale image.
	img, _, err := image.Decode(bytes.NewReader(renderTextPNG(t, "HELLO 123")))
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	raw := make([]byte, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			g := color.GrayModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.Gray)
			raw[y*w+x] = g.Y
		}
	}
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n4 0 obj\n<< /Type /XObject /Subtype /Image /Width ")
	fmt.Fprintf(&pdf, "%d /Height %d /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode /Length %d >>\nstream\n", w, h, z.Len())
	pdf.Write(z.Bytes())
	pdf.WriteString("\nendstream\nendobj\n%%EOF\n")
	res2, err := eng.ExtractPDF(context.Background(), pdf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	norm := strings.Join(strings.Fields(res2.Text), " ")
	if !strings.Contains(norm, "HELLO") || !strings.Contains(res2.Engine, "native") {
		t.Fatalf("pdf image ocr: %+v", res2)
	}
	_ = binary.BigEndian
}

func TestExtractOfficeDocx(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("word/document.xml")
	_, _ = w.Write([]byte(`<?xml version="1.0"?><w:document xmlns:w="x"><w:body><w:p><w:r><w:t>Hallo</w:t></w:r><w:r><w:t>Welt</w:t></w:r></w:p><w:p><w:r><w:t>Zeile Zwei</w:t></w:r></w:p></w:body></w:document>`))
	_ = zw.Close()
	eng := New(Config{DisableTesseract: true})
	res, err := eng.ExtractOffice(context.Background(), buf.Bytes(), "application/vnd.openxmlformats-officedocument.wordprocessingml.document")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "Hallo") || !strings.Contains(res.Text, "Welt") || !strings.Contains(res.Text, "Zeile Zwei") {
		t.Fatalf("office text: %q", res.Text)
	}
}
