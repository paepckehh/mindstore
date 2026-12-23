// Package ocr provides a universal extraction backend for images, PDF and office files.
package ocr

import (
	"context"
	"errors"
	"os/exec"
	"strings"
)

type Config struct {
	LLMURL           string
	LLMToken         string
	LLMModel         string
	Lang             string
	TesseractPath    string
	DisableTesseract bool
	DisableNative    bool
}

type Result struct {
	Text   string
	Engine string
}

type Engine struct {
	cfg       Config
	tesseract string
	llm       *llmClient
}

func New(cfg Config) *Engine {
	if cfg.LLMModel == "" {
		cfg.LLMModel = "latest"
	}
	e := &Engine{cfg: cfg, tesseract: cfg.TesseractPath}
	if e.tesseract == "" && !cfg.DisableTesseract {
		if p, err := exec.LookPath("tesseract"); err == nil {
			e.tesseract = p
		}
	}
	if strings.TrimSpace(cfg.LLMURL) != "" {
		e.llm = newLLMClient(cfg.LLMURL, cfg.LLMToken, cfg.LLMModel)
	}
	return e
}

func (e *Engine) Status() map[string]any {
	if e == nil {
		return map[string]any{"llm": false, "tesseract": false, "native": false}
	}
	return map[string]any{
		"llm":       e.llm != nil,
		"tesseract": e.tesseract != "",
		"native":    !e.cfg.DisableNative,
	}
}

func (e *Engine) PrimaryName() string {
	if e == nil {
		return "none"
	}
	if e.llm != nil {
		return "llm"
	}
	if e.tesseract != "" {
		return "tesseract"
	}
	return "native"
}

// ExtractImage recognizes text in a bitmap image using the best available engine.
func (e *Engine) ExtractImage(ctx context.Context, data []byte, media string) (Result, error) {
	if e == nil || len(data) == 0 {
		return Result{Engine: "none"}, errors.New("ocr: empty input")
	}
	var errs []error
	if e.llm != nil {
		if text, err := e.llm.OCR(ctx, data, normalizeMedia(media)); err == nil && strings.TrimSpace(text) != "" {
			return Result{Text: strings.TrimSpace(text), Engine: "llm"}, nil
		} else if err != nil {
			errs = append(errs, err)
		}
	}
	if e.tesseract != "" {
		if text, err := tesseractOCR(ctx, e.tesseract, data, normalizeMedia(media), e.cfg.Lang); err == nil && strings.TrimSpace(text) != "" {
			return Result{Text: strings.TrimSpace(text), Engine: "tesseract"}, nil
		} else if err != nil {
			errs = append(errs, err)
		}
	}
	if !e.cfg.DisableNative {
		if text, err := nativeOCR(data); err == nil && strings.TrimSpace(text) != "" {
			return Result{Text: strings.TrimSpace(text), Engine: "native"}, nil
		} else if err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return Result{Engine: "none"}, errs[0]
	}
	return Result{Engine: "none"}, errors.New("ocr: no text detected")
}

func normalizeMedia(media string) string {
	media = strings.ToLower(strings.TrimSpace(strings.Split(media, ";")[0]))
	switch media {
	case "image/jpg", "image/pjpeg":
		return "image/jpeg"
	}
	if !strings.HasPrefix(media, "image/") {
		return "image/png"
	}
	return media
}
