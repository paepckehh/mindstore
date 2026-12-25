// Package checkin normalizes and compresses uploaded content and extracts index text.
package checkin

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"regexp"
	"strings"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"

	"paepcke.de/mindstore/internal/ocr"
	"paepcke.de/mindstore/internal/store"
)

type Step struct {
	Type   string `json:"type,omitempty"`
	ID     string `json:"id"`
	Label  string `json:"label"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	Why    string `json:"why,omitempty"`
}

type Result struct {
	Data      []byte
	Media     string
	Encoding  string
	IndexText string
	OCREngine string
}

type Processor struct {
	OCR *ocr.Engine
}

func New(engine *ocr.Engine) *Processor { return &Processor{OCR: engine} }

func emit(emit func(Step), s Step) {
	if emit != nil {
		s.Type = "step"
		emit(s)
	}
}

func (p *Processor) Process(ctx context.Context, kind store.Kind, media string, data []byte, out func(Step)) (Result, error) {
	media = normalizeMedia(media)
	if kind == store.KindPDF || media == "application/pdf" {
		return p.processPDF(ctx, data, out)
	}
	if strings.HasPrefix(media, "image/") && media != "image/svg+xml" {
		return p.processImage(ctx, data, media, out)
	}
	if kind == store.KindOffice || isOfficeMedia(media) {
		return p.processOffice(ctx, data, media, out)
	}
	if kind == store.KindMarkdown || strings.HasPrefix(media, "text/") {
		return p.processText(data, media, out)
	}
	emit(out, Step{ID: "analyze", Label: "Format prüfen", Status: "done", Detail: fmt.Sprintf("%s · %s", media, humanBytes(int64(len(data)))), Why: "Keine spezielle Optimierung nötig"})
	return Result{Data: data, Media: media}, nil
}

func normalizeMedia(m string) string {
	m = strings.ToLower(strings.TrimSpace(strings.Split(m, ";")[0]))
	if m == "" {
		return "application/octet-stream"
	}
	return m
}

func isOfficeMedia(m string) bool {
	return strings.Contains(m, "officedocument") || strings.Contains(m, "opendocument") ||
		strings.HasSuffix(m, "msword") || strings.HasSuffix(m, "ms-excel") || strings.HasSuffix(m, "ms-powerpoint")
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func percentSaving(before, after int) string {
	if before <= 0 {
		return ""
	}
	pct := 100 - (after*100)/before
	if pct < 0 {
		pct = 0
	}
	return fmt.Sprintf("−%d%%", pct)
}

func (p *Processor) processText(data []byte, media string, out func(Step)) (Result, error) {
	emit(out, Step{ID: "analyze", Label: "Text prüfen", Status: "done", Detail: fmt.Sprintf("%s · %s", media, humanBytes(int64(len(data)))), Why: "Markdown/Text wird für den Volltextindex gelesen"})
	emit(out, Step{ID: "compress", Label: "Text komprimieren", Status: "running"})
	stored, enc := store.CompressTextContent(data)
	if enc == "zstd" {
		emit(out, Step{ID: "compress", Label: "Text komprimieren", Status: "done", Detail: fmt.Sprintf("%s → %s (%s)", humanBytes(int64(len(data))), humanBytes(int64(len(stored))), percentSaving(len(data), len(stored))), Why: "zstd Best-Kompression, pure Go, verlustfrei"})
	} else {
		emit(out, Step{ID: "compress", Label: "Text komprimieren", Status: "done", Detail: "unkomprimiert gespeichert", Why: "Komprimierung bringt bei dieser Größe keinen Gewinn"})
	}
	emit(out, Step{ID: "index", Label: "Suchindex vorbereiten", Status: "done", Detail: "Titel, Untertitel, Inhalt und Indexfeld", Why: "FTS5-Volltextsuche"})
	return Result{Data: stored, Media: media, Encoding: enc}, nil
}

func (p *Processor) processOffice(ctx context.Context, data []byte, media string, out func(Step)) (Result, error) {
	emit(out, Step{ID: "analyze", Label: "Dokument prüfen", Status: "running"})
	emit(out, Step{ID: "analyze", Label: "Dokument prüfen", Status: "done", Detail: fmt.Sprintf("Office-Dokument · %s", humanBytes(int64(len(data)))), Why: "Office-Formate sind bereits ZIP-komprimiert"})
	emit(out, Step{ID: "ocr", Label: "Text extrahieren", Status: "running"})
	text := ""
	eng := p.OCR
	if eng == nil {
		eng = ocr.New(ocr.Config{DisableTesseract: true, DisableNative: true})
	}
	if res, err := eng.ExtractOffice(ctx, data, media); err == nil {
		text = res.Text
	}
	if text != "" {
		emit(out, Step{ID: "ocr", Label: "Text extrahieren", Status: "done", Detail: fmt.Sprintf("%d Zeichen erkannt", len([]rune(text))), Why: "Dokumenttext für den Volltextindex"})
	} else {
		emit(out, Step{ID: "ocr", Label: "Text extrahieren", Status: "done", Detail: "kein Text gefunden", Why: "Dokument enthält keinen extrahierbaren Text"})
	}
	emit(out, Step{ID: "index", Label: "Indexfeld", Status: "done", Detail: "Text ins zstd-komprimierte Indexfeld übernommen", Why: "Volltextsuche über alle Knoten"})
	return Result{Data: data, Media: media, IndexText: text, OCREngine: "office-extract"}, nil
}

func (p *Processor) processImage(ctx context.Context, data []byte, media string, out func(Step)) (Result, error) {
	emit(out, Step{ID: "analyze", Label: "Bild prüfen", Status: "running"})
	cfg, format, cfgErr := image.DecodeConfig(bytes.NewReader(data))
	analyzeDetail := fmt.Sprintf("%s · %s", media, humanBytes(int64(len(data))))
	if cfgErr == nil {
		analyzeDetail = fmt.Sprintf("%s · %dx%d · %s", media, cfg.Width, cfg.Height, humanBytes(int64(len(data))))
	}
	emit(out, Step{ID: "analyze", Label: "Bild prüfen", Status: "done", Detail: analyzeDetail, Why: "Bitmap erkannt"})

	emit(out, Step{ID: "compress", Label: "Bild neu komprimieren", Status: "running"})
	finalData, finalMedia, detail, err := recompressImage(data, media, format)
	if err != nil {
		finalData, finalMedia = data, media
		detail = "Original beibehalten · " + err.Error()
	} else {
		detail = fmt.Sprintf("%s → %s (%s) · %s", humanBytes(int64(len(data))), humanBytes(int64(len(finalData))), percentSaving(len(data), len(finalData)), finalMedia)
	}
	emit(out, Step{ID: "compress", Label: "Bild neu komprimieren", Status: "done", Detail: detail, Why: "Metadaten entfernt, JPEG Q82 / PNG BestCompression, kleine Datei"})

	indexText := ""
	engineName := ""
	if p.OCR != nil {
		emit(out, Step{ID: "ocr", Label: "Texterkennung (OCR)", Status: "running"})
		res, oerr := p.OCR.ExtractImage(ctx, finalData, finalMedia)
		if oerr == nil && strings.TrimSpace(res.Text) != "" {
			indexText = res.Text
			engineName = res.Engine
			emit(out, Step{ID: "ocr", Label: "Texterkennung (OCR)", Status: "done", Detail: fmt.Sprintf("%d Zeichen · %s", len([]rune(res.Text)), res.Engine), Why: "Bildtext für den Volltextindex"})
		} else {
			detail := "kein Text erkannt"
			if oerr != nil {
				detail = "übersprungen · " + oerr.Error()
			}
			emit(out, Step{ID: "ocr", Label: "Texterkennung (OCR)", Status: "done", Detail: detail, Why: "Kein OCR-Text gefunden"})
		}
	}
	emit(out, Step{ID: "index", Label: "Indexfeld", Status: "done", Detail: "OCR-Text ins zstd-komprimierte Indexfeld übernommen", Why: "Volltextsuche über Bildinhalte"})
	return Result{Data: finalData, Media: finalMedia, IndexText: indexText, OCREngine: engineName}, nil
}

func recompressImage(data []byte, media, format string) ([]byte, string, string, error) {
	if media == "image/gif" || format == "gif" {
		return data, media, "GIF unverändert (Animation geschützt)", nil
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return data, media, "", err
	}
	if int64(cfg.Width)*int64(cfg.Height) > 40_000_000 {
		return data, media, "", errors.New("Bild zu groß")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, media, "", err
	}
	if orient := jpegOrientation(data); orient > 1 {
		img = applyOrientation(img, orient)
	}
	var candidates []struct {
		data  []byte
		media string
	}
	if imageOpaque(img) {
		if jpg, ok := encodeJPEG(img); ok {
			candidates = append(candidates, struct {
				data  []byte
				media string
			}{jpg, "image/jpeg"})
		}
	}
	var pngBuf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&pngBuf, img); err == nil {
		candidates = append(candidates, struct {
			data  []byte
			media string
		}{pngBuf.Bytes(), "image/png"})
	}
	bestData := data
	bestMedia := media
	bestLabel := "Original ist am kleinsten"
	for _, c := range candidates {
		if len(c.data) > 0 && len(c.data) < len(bestData) {
			bestData = c.data
			bestMedia = c.media
			bestLabel = "neu kodiert"
		}
	}
	if len(bestData) == len(data) {
		return data, media, bestLabel, nil
	}
	return bestData, bestMedia, bestLabel, nil
}

func imageOpaque(img image.Image) bool {
	b := img.Bounds()
	if o, ok := img.(interface{ Opaque() bool }); ok {
		return o.Opaque()
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0xffff {
				return false
			}
		}
	}
	return true
}

func encodeJPEG(img image.Image) ([]byte, bool) {
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Over)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 82}); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}

func (p *Processor) processPDF(ctx context.Context, data []byte, out func(Step)) (Result, error) {
	emit(out, Step{ID: "analyze", Label: "PDF prüfen", Status: "running"})
	active := detectActivePDF(data)
	pages := countPDFPages(data)
	detail := fmt.Sprintf("PDF · %d Seiten · %s", pages, humanBytes(int64(len(data))))
	if len(active) > 0 {
		detail += " · aktiv: " + strings.Join(active, ", ")
	}
	emit(out, Step{ID: "analyze", Label: "PDF prüfen", Status: "done", Detail: detail, Why: "Struktur und aktive Inhalte erfassen"})

	emit(out, Step{ID: "sanitize", Label: "PDF bereinigen", Status: "running"})
	finalData := append([]byte(nil), data...)
	optDetail := ""
	optWhy := "Archiv-PDF: JavaScript, Aktionen, Formulare, Anhänge und Metadaten entfernt, Objekte neu komprimiert"
	if len(active) == 0 {
		optDetail = "keine aktiven Inhalte gefunden; "
	}
	sanitized, err := sanitizeAndOptimizePDF(ctx, data)
	if err != nil || len(sanitized) == 0 {
		if err == nil {
			err = errors.New("leeres Ergebnis")
		}
		emit(out, Step{ID: "sanitize", Label: "PDF bereinigen", Status: "done", Detail: "Original beibehalten · " + err.Error(), Why: "Datei konnte nicht sicher neu geschrieben werden"})
	} else {
		finalData = sanitized
		emit(out, Step{ID: "sanitize", Label: "PDF bereinigen", Status: "done", Detail: fmt.Sprintf("%s%s → %s (%s)", optDetail, humanBytes(int64(len(data))), humanBytes(int64(len(finalData))), percentSaving(len(data), len(finalData))), Why: optWhy})
	}

	indexText := ""
	engineName := ""
	if p.OCR != nil {
		emit(out, Step{ID: "ocr", Label: "Texterkennung (PDF)", Status: "running"})
		res, oerr := p.OCR.ExtractPDF(ctx, finalData)
		if oerr == nil && strings.TrimSpace(res.Text) != "" {
			indexText = res.Text
			engineName = res.Engine
			emit(out, Step{ID: "ocr", Label: "Texterkennung (PDF)", Status: "done", Detail: fmt.Sprintf("%d Zeichen · %s", len([]rune(res.Text)), res.Engine), Why: "Textschicht + OCR eingebetteter Bilder für den Index"})
		} else {
			detail := "kein Text erkannt"
			if oerr != nil {
				detail = "übersprungen · " + oerr.Error()
			}
			emit(out, Step{ID: "ocr", Label: "Texterkennung (PDF)", Status: "done", Detail: detail, Why: "PDF enthält keinen extrahierbaren Text"})
		}
	}
	emit(out, Step{ID: "index", Label: "Indexfeld", Status: "done", Detail: "PDF-Text ins zstd-komprimierte Indexfeld übernommen", Why: "Volltextsuche über PDF-Inhalte"})
	return Result{Data: finalData, Media: "application/pdf", IndexText: indexText, OCREngine: engineName}, nil
}

func detectActivePDF(data []byte) []string {
	features := []struct{ label, token string }{
		{"JavaScript", "/JavaScript"}, {"JS", "/JS"}, {"OpenAction", "/OpenAction"},
		{"Aktionen", "/AA"}, {"Formulare", "/AcroForm"}, {"Anhänge", "/EmbeddedFile"},
		{"Launch", "/Launch"}, {"RichMedia", "/RichMedia"}, {"Metadaten", "/Metadata"},
	}
	var found []string
	for _, f := range features {
		if bytes.Contains(data, []byte(f.token)) {
			found = append(found, f.label)
		}
	}
	return found
}

var pageObjRe = regexp.MustCompile(`/Type\s*/Page\b`)

func countPDFPages(data []byte) int {
	n := len(pageObjRe.FindAll(data, 8))
	if n == 0 {
		return 1
	}
	return n
}

func sanitizeAndOptimizePDF(ctx context.Context, data []byte) ([]byte, error) {
	conf := model.NewStatelessConfiguration()
	conf.Offline = true
	conf.ValidationMode = model.ValidationRelaxed
	conf.Optimize = true
	conf.OptimizeBeforeWriting = true
	conf.WriteObjectStream = true
	conf.WriteXRefStream = true
	conf.PostProcessValidate = false
	pctx, err := api.ReadValidateAndOptimize(ctx, bytes.NewReader(data), conf, nil)
	if err != nil {
		return nil, err
	}
	root := pctx.XRefTable.RootDict
	if root != nil {
		for _, key := range []string{"OpenAction", "AA", "AcroForm", "Metadata", "Outlines", "Names", "PieceInfo", "Collection", "Perms", "Legal", "Requirements", "NeedsRendering", "OCProperties", "StructTreeRoot", "MarkInfo"} {
			delete(root, key)
		}
	}
	_ = pctx.XRefTable.RemoveNameTree(ctx, "JavaScript")
	_ = pctx.XRefTable.RemoveNameTree(ctx, "EmbeddedFiles")
	if pctx.PageCount > 0 {
		pages := types.IntSet{}
		for i := 1; i <= pctx.PageCount; i++ {
			pages[i] = true
		}
		_, _ = pdfcpu.RemoveAnnotations(ctx, pctx, pages, nil, nil, false)
	}
	pctx.XRefTable.Info = nil
	pctx.XRefTable.Title, pctx.XRefTable.Subject, pctx.XRefTable.Author = "", "", ""
	pctx.XRefTable.Creator, pctx.XRefTable.Producer, pctx.XRefTable.Keywords = "", "", ""
	pctx.XRefTable.Properties = map[string]string{}
	var out bytes.Buffer
	if err := api.WriteContext(ctx, pctx, &out); err != nil {
		return nil, err
	}
	if out.Len() < 16 || !bytes.HasPrefix(out.Bytes(), []byte("%PDF-")) {
		return nil, errors.New("ungültiges PDF-Ergebnis")
	}
	return out.Bytes(), nil
}

func jpegOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 1
	}
	i := 2
	for i+4 <= len(data) {
		if data[i] != 0xff {
			i++
			continue
		}
		for i < len(data) && data[i] == 0xff {
			i++
		}
		if i >= len(data) {
			break
		}
		marker := data[i]
		i++
		if marker == 0xd9 || marker == 0xda {
			break
		}
		if marker == 0x01 || (marker >= 0xd0 && marker <= 0xd7) {
			continue
		}
		if i+2 > len(data) {
			break
		}
		segLen := int(binary.BigEndian.Uint16(data[i : i+2]))
		if segLen < 2 || i+segLen > len(data) {
			break
		}
		if marker == 0xe1 {
			payload := data[i+2 : i+segLen]
			if bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
				if o := tiffOrientation(payload[6:]); o >= 1 && o <= 8 {
					return o
				}
			}
		}
		i += segLen
	}
	return 1
}

func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	if bo.Uint16(t[2:4]) != 42 {
		return 1
	}
	ifd := int(bo.Uint32(t[4:8]))
	if ifd < 0 || ifd+2 > len(t) {
		return 1
	}
	n := int(bo.Uint16(t[ifd : ifd+2]))
	pos := ifd + 2
	for j := 0; j < n && pos+12 <= len(t); j++ {
		entry := t[pos : pos+12]
		pos += 12
		if bo.Uint16(entry[0:2]) == 0x0112 {
			typ := bo.Uint16(entry[2:4])
			cnt := bo.Uint32(entry[4:8])
			if typ == 3 && cnt >= 1 {
				return int(bo.Uint16(entry[8:10]))
			}
		}
	}
	return 1
}

func applyOrientation(img image.Image, orient int) image.Image {
	if orient <= 1 || orient > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if orient >= 5 {
		dw, dh = h, w
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for sy := 0; sy < h; sy++ {
		for sx := 0; sx < w; sx++ {
			var dx, dy int
			switch orient {
			case 2:
				dx, dy = w-1-sx, sy
			case 3:
				dx, dy = w-1-sx, h-1-sy
			case 4:
				dx, dy = sx, h-1-sy
			case 5:
				dx, dy = sy, sx
			case 6:
				dx, dy = h-1-sy, sx
			case 7:
				dx, dy = h-1-sy, w-1-sx
			case 8:
				dx, dy = sy, w-1-sx
			}
			dst.SetNRGBA(dx, dy, color.NRGBAModel.Convert(img.At(b.Min.X+sx, b.Min.Y+sy)).(color.NRGBA))
		}
	}
	return dst
}
