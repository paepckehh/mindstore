package ocr

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf16"
)

// ExtractOffice extracts visible text from OOXML/ODF documents or legacy binaries.
func (e *Engine) ExtractOffice(ctx context.Context, data []byte, media string) (Result, error) {
	text, err := extractOfficeText(ctx, data)
	if err != nil || strings.TrimSpace(text) == "" {
		return Result{Engine: "office-extract"}, errors.New("office: no text extracted")
	}
	return Result{Text: strings.TrimSpace(text), Engine: "office-extract"}, nil
}

func extractOfficeText(ctx context.Context, data []byte) (string, error) {
	if len(data) >= 4 && bytes.Equal(data[:4], []byte("PK\x03\x04")) {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return "", err
		}
		var sb strings.Builder
		var total int64
		for _, f := range zr.File {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if !officePart(f.Name) {
				continue
			}
			if f.UncompressedSize64 > 16<<20 {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				continue
			}
			b, err := io.ReadAll(io.LimitReader(rc, 16<<20))
			_ = rc.Close()
			if err != nil {
				continue
			}
			total += int64(len(b))
			if total > 32<<20 {
				break
			}
			txt := xmlText(b)
			if txt != "" {
				if sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				sb.WriteString(txt)
			}
		}
		return sb.String(), nil
	}
	return legacyOfficeStrings(data), nil
}

func officePart(name string) bool {
	n := strings.ToLower(name)
	switch {
	case n == "word/document.xml", strings.HasPrefix(n, "word/header"), strings.HasPrefix(n, "word/footer"),
		n == "word/footnotes.xml", n == "word/endnotes.xml":
		return true
	case n == "xl/sharedstrings.xml", strings.HasPrefix(n, "xl/worksheets/sheet"):
		return true
	case strings.HasPrefix(n, "ppt/slides/slide"), strings.HasPrefix(n, "ppt/notesslides/"):
		return true
	case n == "content.xml", n == "meta.xml":
		return true
	}
	return false
}

func xmlText(b []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(b))
	var sb strings.Builder
	var lastSpace bool
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.CharData:
			s := strings.TrimSpace(string(t))
			if s == "" {
				continue
			}
			if !lastSpace && sb.Len() > 0 {
				sb.WriteByte(' ')
			}
			sb.WriteString(s)
			lastSpace = false
		case xml.StartElement:
			ln := strings.ToLower(t.Name.Local)
			if ln == "br" || ln == "tab" {
				sb.WriteByte(' ')
				lastSpace = true
			}
		case xml.EndElement:
			ln := strings.ToLower(t.Name.Local)
			if ln == "p" || ln == "tr" || ln == "row" || ln == "paragraph" {
				sb.WriteByte('\n')
				lastSpace = true
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

func legacyOfficeStrings(data []byte) string {
	var sb strings.Builder
	appendRun := func(r []rune) {
		if len(r) >= 4 {
			if sb.Len() > 0 {
				sb.WriteByte(' ')
			}
			sb.WriteString(string(r))
		}
	}
	var run []rune
	flush := func() {
		appendRun(run)
		run = run[:0]
	}
	for i := 0; i < len(data); i++ {
		c := data[i]
		if c >= 0x20 && c < 0x7f {
			run = append(run, rune(c))
		} else {
			flush()
		}
	}
	flush()
	// UTF-16LE runs
	for i := 0; i+1 < len(data); {
		r := rune(utf16.Decode([]uint16{uint16(data[i]) | uint16(data[i+1])<<8})[0])
		if unicode.IsPrint(r) && !unicode.IsControl(r) {
			run = append(run, r)
			i += 2
		} else {
			flush()
			i += 2
		}
	}
	flush()
	return strings.TrimSpace(sb.String())
}
