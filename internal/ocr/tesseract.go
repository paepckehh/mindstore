package ocr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func tesseractOCR(ctx context.Context, bin string, data []byte, media, lang string) (string, error) {
	ext := ".png"
	switch media {
	case "image/jpeg":
		ext = ".jpg"
	case "image/gif":
		ext = ".gif"
	case "image/webp":
		ext = ".webp"
	case "image/tiff":
		ext = ".tiff"
	case "image/bmp":
		ext = ".bmp"
	}
	f, err := os.CreateTemp("", "mindstore-ocr-*"+ext)
	if err != nil {
		return "", err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	args := []string{name, "stdout", "--psm", "6"}
	if strings.TrimSpace(lang) != "" {
		args = append(args, "-l", strings.TrimSpace(lang))
	}
	cmd := exec.CommandContext(cctx, bin, args...)
	cmd.Env = append(os.Environ(), "OMP_THREAD_LIMIT=1")
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		if cctx.Err() != nil {
			return "", cctx.Err()
		}
		return "", fmt.Errorf("tesseract: %w: %s", err, strings.TrimSpace(errBuf.String()))
	}
	text := strings.TrimSpace(out.String())
	if text == "" {
		return "", errors.New("tesseract: empty output")
	}
	return text, nil
}

var _ = filepath.Ext
