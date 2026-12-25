package ocr

import (
	"bytes"
	"compress/zlib"
	"testing"
)

// buildFlatePDF builds a minimal PDF whose body consists of n zlib streams,
// each expanding to payload of pseudo text operators.
func buildFlatePDF(n int, payload []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	for i := 0; i < n; i++ {
		var z bytes.Buffer
		w := zlib.NewWriter(&z)
		_, _ = w.Write(payload)
		_ = w.Close()
		buf.WriteString("<< /Filter /FlateDecode /Length " + itoa(z.Len()) + " >>\nstream\n")
		buf.Write(z.Bytes())
		buf.WriteString("\nendstream\n")
	}
	buf.WriteString("%%EOF\n")
	return buf.Bytes()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for n > 0 {
		d = append([]byte{byte('0' + n%10)}, d...)
		n /= 10
	}
	return string(d)
}

// incompressiblePayload returns data containing BT/Tj markers that zlib
// cannot compress below ~its own length.
func incompressiblePayload(n int) []byte {
	rng := uint32(123456789)
	b := make([]byte, 0, n)
	for len(b) < n {
		rng = rng*1664525 + 1013904223
		b = append(b, byte(rng>>24))
	}
	copy(b, []byte("BT (x) Tj"))
	return b
}

func TestExtractPDFTextLayerCapsOutput(t *testing.T) {
	t.Parallel()
	// 40 streams x 3 MiB expandable payload would be 120 MiB without the cap;
	// the builder must stop well below maxPDFTextOut.
	payload := bytes.Repeat([]byte("(A) Tj "), 512*1024) // > 3 MiB decoded
	data := buildFlatePDF(40, payload)
	got := extractPDFTextLayer(data)
	if len(got) > 3*maxPDFTextOut {
		t.Fatalf("output not capped: %d bytes", len(got))
	}
	if got == "" {
		t.Fatal("no text extracted")
	}
}

func TestExtractPDFTextLayerCapsStreamCount(t *testing.T) {
	t.Parallel()
	// More streams than the cap: extraction must terminate and only the
	// first maxPDFTextStreams streams may contribute text.
	payload := []byte("(hi) Tj")
	data := buildFlatePDF(maxPDFTextStreams+50, payload)
	got := extractPDFTextLayer(data)
	count := bytes.Count([]byte(got), []byte("hi"))
	if count > maxPDFTextStreams {
		t.Fatalf("stream count not capped: %d", count)
	}
	if count == 0 {
		t.Fatal("no text extracted")
	}
}

func TestExtractPDFTextLayerSkipsHugeCompressedStream(t *testing.T) {
	t.Parallel()
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	_, _ = w.Write(incompressiblePayload(300 << 10))
	_ = w.Close()
	if z.Len() <= maxPDFStreamPayload {
		t.Fatalf("test payload too small: %d", z.Len())
	}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n<< /Filter /FlateDecode >>\nstream\n")
	buf.Write(z.Bytes())
	buf.WriteString("endstream\n%%EOF\n")
	if got := extractPDFTextLayer(buf.Bytes()); got != "" {
		t.Fatalf("oversized compressed stream fully decompressed: %d bytes", len(got))
	}
}

func TestExtractPDFTextLayerNormalStreamStillExtracted(t *testing.T) {
	t.Parallel()
	data := buildFlatePDF(2, []byte("(hello) Tj"))
	if got := extractPDFTextLayer(data); got == "" {
		t.Fatal("normal stream lost")
	}
}
