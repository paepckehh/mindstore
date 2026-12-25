package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
)

const maxIndexTextLen = 4 << 20

var (
	indexEncoderPool = sync.Pool{New: func() any {
		w, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBestCompression))
		return w
	}}
	indexUltraEncoderPool = sync.Pool{New: func() any {
		w, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedUltraCompression))
		return w
	}}
	indexDecoderPool = sync.Pool{New: func() any {
		r, _ := zstd.NewReader(nil)
		return r
	}}
)

func encodeIndexText(text string) []byte {
	if text == "" {
		return nil
	}
	if len(text) > maxIndexTextLen {
		text = text[:maxIndexTextLen]
	}
	pool := &indexEncoderPool
	if len(text) >= 256<<10 {
		pool = &indexUltraEncoderPool
	}
	w := pool.Get().(*zstd.Encoder)
	out := w.EncodeAll([]byte(text), nil)
	pool.Put(w)
	return out
}

func decodeIndexText(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	r := indexDecoderPool.Get().(*zstd.Decoder)
	out, err := r.DecodeAll(raw, nil)
	indexDecoderPool.Put(r)
	if err != nil {
		return ""
	}
	return string(out)
}

// IndexText returns the decompressed supplemental index text of a node.
func (s *Store) IndexText(n *Node) string {
	if n == nil || !n.HasIndex || s.idx == nil {
		return ""
	}
	raw, err := s.idx.Read(n.ID)
	if err != nil {
		return ""
	}
	return decodeIndexText(raw)
}

func (s *Store) writeIndexText(id uuid.UUID, text string) error {
	if s.idx == nil {
		return nil
	}
	if text == "" {
		return s.idx.Delete(id)
	}
	return s.idx.Put(id, encodeIndexText(text))
}

func sanitizeIndexText(v string) string {
	var b strings.Builder
	b.Grow(len(v))
	lastSpace := false
	for _, r := range v {
		if r < 0x20 || r == 0x7f || r == 0x01 || r == 0x02 {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		lastSpace = r == ' '
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func opIndexNode(tx *sql.Tx, op *Op) error {
	id := op.NodeID.String()
	if _, err := tx.Exec(`DELETE FROM node_fts WHERE node_id = ?`, id); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO node_fts(node_id, space_id, title, subtitle, body, index_text) VALUES(?,?,?,?,?,?)`,
		id, op.Space.String(), sanitizeIndexText(op.Title), sanitizeIndexText(op.Subtitle),
		sanitizeIndexText(op.Body), sanitizeIndexText(op.IndexText))
	return err
}

func opDeleteIndex(tx *sql.Tx, op *Op) error {
	if op.NodeID != uuid.Nil {
		_, err := tx.Exec(`DELETE FROM node_fts WHERE node_id = ?`, op.NodeID.String())
		return err
	}
	if op.Space != uuid.Nil {
		_, err := tx.Exec(`DELETE FROM node_fts WHERE space_id = ?`, op.Space.String())
		return err
	}
	_, err := tx.Exec(`DELETE FROM node_fts`)
	return err
}

func (s *Store) ResetSearchIndex(ctx context.Context) error {
	return s.Do(ctx, &Op{Type: OpResetIndex})
}

type SearchFilter struct {
	Kinds   map[int]bool
	Creator string
	From    time.Time
	To      time.Time
}

type FTSHit struct {
	NodeID   uuid.UUID
	Rank     float64
	Matched  []string
	Title    string
	Subtitle string
	Body     string
	Index    string
}

// SearchFTS runs a prefix-aware FTS5 query against the maintained index.
func (s *Store) SearchFTS(ctx context.Context, space uuid.UUID, match string, f SearchFilter, limit int) ([]FTSHit, error) {
	if strings.TrimSpace(match) == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 2000 {
		limit = 2000
	}
	var sb strings.Builder
	sb.WriteString(`SELECT node_fts.node_id, bm25(node_fts), `)
	sb.WriteString(`snippet(node_fts, 2, char(1), char(2), '…', 24), `)
	sb.WriteString(`snippet(node_fts, 3, char(1), char(2), '…', 24), `)
	sb.WriteString(`snippet(node_fts, 4, char(1), char(2), '…', 32), `)
	sb.WriteString(`snippet(node_fts, 5, char(1), char(2), '…', 32) `)
	sb.WriteString(`FROM node_fts JOIN nodes n ON lower(hex(n.id)) = replace(node_fts.node_id, '-', '') `)
	sb.WriteString(`WHERE node_fts MATCH ? AND node_fts.space_id = ?`)
	args := []any{match, space.String()}
	if len(f.Kinds) > 0 {
		sb.WriteString(` AND n.kind IN (`)
		i := 0
		for k := range f.Kinds {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteByte('?')
			args = append(args, k)
			i++
		}
		sb.WriteByte(')')
	}
	if f.Creator != "" {
		sb.WriteString(` AND (lower(n.created_by) LIKE ? OR lower(n.updated_by) LIKE ?)`)
		like := "%" + strings.ToLower(f.Creator) + "%"
		args = append(args, like, like)
	}
	if !f.From.IsZero() {
		sb.WriteString(` AND n.created_at >= ?`)
		args = append(args, f.From.UnixNano())
	}
	if !f.To.IsZero() {
		sb.WriteString(` AND n.created_at <= ?`)
		args = append(args, f.To.UnixNano())
	}
	sb.WriteString(` ORDER BY bm25(node_fts) LIMIT ?`)
	args = append(args, limit)
	rows, err := s.readerDB.QueryContext(ctx, sb.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FTSHit
	for rows.Next() {
		var idString string
		var rank float64
		var titleS, subS, bodyS, idxS string
		if err := rows.Scan(&idString, &rank, &titleS, &subS, &bodyS, &idxS); err != nil {
			return nil, err
		}
		id, err := uuid.Parse(idString)
		if err != nil {
			continue
		}
		hit := FTSHit{NodeID: id, Rank: rank}
		parseSnippet := func(field, raw string) {
			plain, ok := extractSnippet(raw)
			if !ok {
				return
			}
			hit.Matched = append(hit.Matched, field)
			switch field {
			case "title":
				hit.Title = plain
			case "subtitle":
				hit.Subtitle = plain
			case "content":
				hit.Body = plain
			case "index":
				hit.Index = plain
			}
		}
		parseSnippet("title", titleS)
		parseSnippet("subtitle", subS)
		parseSnippet("content", bodyS)
		parseSnippet("index", idxS)
		out = append(out, hit)
	}
	return out, rows.Err()
}

func extractSnippet(raw string) (string, bool) {
	start := strings.IndexByte(raw, 0x01)
	end := strings.IndexByte(raw, 0x02)
	if start < 0 || end < 0 || end < start {
		return "", false
	}
	clean := strings.ReplaceAll(raw, "\x01", "")
	clean = strings.ReplaceAll(clean, "\x02", "")
	clean = strings.Join(strings.Fields(clean), " ")
	return strings.TrimSpace(clean), true
}

// BuildFTSQuery converts user input into a safe prefix AND query.
func BuildFTSQuery(q string) string {
	var terms []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		t := cur.String()
		cur.Reset()
		if t == "" {
			return
		}
		quoted := strings.ReplaceAll(t, `"`, `""`)
		terms = append(terms, fmt.Sprintf(`"%s"*`, quoted))
	}
	for _, r := range strings.ToLower(q) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r > 127 {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return strings.Join(terms, " AND ")
}

// FTSRowCount returns the number of rows currently held in the FTS5 index.
func (s *Store) FTSRowCount(ctx context.Context) (int, error) {
	var n int
	err := s.readerDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM node_fts`).Scan(&n)
	return n, err
}
