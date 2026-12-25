package ocr

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

func renderTextPNG(t *testing.T, text string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 420, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 420; x++ {
			img.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	d := font.Drawer{Dst: img, Src: image.Black, Face: basicfont.Face7x13, Dot: fixed.P(12, 28)}
	d.DrawString(text)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestNativeOCRCleanText(t *testing.T) {
	t.Parallel()
	pngData := renderTextPNG(t, "HELLO 123")
	got, err := nativeOCR(pngData)
	if err != nil {
		t.Fatal(err)
	}
	norm := strings.Join(strings.Fields(got), " ")
	if !strings.Contains(norm, "HELLO") || !strings.Contains(norm, "123") {
		t.Fatalf("native ocr result %q", norm)
	}
}

func TestLLMOCRPriorityAndFallback(t *testing.T) {
	t.Parallel()
	var gotDataURI bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content []struct {
					Type     string `json:"type"`
					ImageURL struct {
						URL string `json:"url"`
					} `json:"image_url"`
				} `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Messages) > 0 && len(req.Messages[0].Content) > 1 {
			gotDataURI = strings.HasPrefix(req.Messages[0].Content[1].ImageURL.URL, "data:image/png;base64,")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{"content": "Vom LLM erkannt"}}}})
	}))
	defer srv.Close()
	eng := New(Config{LLMURL: srv.URL, LLMToken: "tok", DisableTesseract: true})
	res, err := eng.ExtractImage(context.Background(), renderTextPNG(t, "HELLO"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	if res.Engine != "llm" || res.Text != "Vom LLM erkannt" || !gotDataURI {
		t.Fatalf("unexpected llm result: %+v dataURI=%v", res, gotDataURI)
	}
	// A broken LLM endpoint falls back to the native engine.
	eng2 := New(Config{LLMURL: "http://127.0.0.1:1", DisableTesseract: true})
	res2, err := eng2.ExtractImage(context.Background(), renderTextPNG(t, "HELLO 123"), "image/png")
	if err != nil || res2.Engine != "native" || !strings.Contains(res2.Text, "HELLO") {
		t.Fatalf("fallback failed: %+v err=%v", res2, err)
	}
	_ = io.Discard
}
