package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"sync"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"

	"paepcke.de/mindstore/internal/filestore"
)

type BlobInfo struct {
	Size      int64
	MediaType string
	Encoding  string
}

var (
	contentEncoderPool = sync.Pool{New: func() any {
		w, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBestCompression))
		return w
	}}
	contentUltraPool = sync.Pool{New: func() any {
		w, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedUltraCompression))
		return w
	}}
	contentDecoderPool = sync.Pool{New: func() any {
		r, _ := zstd.NewReader(nil)
		return r
	}}
)

// CompressTextContent applies zstd when it reduces the payload.
func CompressTextContent(data []byte) ([]byte, string) {
	if len(data) < 128 {
		return data, ""
	}
	pool := &contentEncoderPool
	if len(data) >= 256<<10 {
		pool = &contentUltraPool
	}
	w := pool.Get().(*zstd.Encoder)
	out := w.EncodeAll(data, nil)
	pool.Put(w)
	if len(out) >= len(data) {
		return data, ""
	}
	return out, "zstd"
}

func DecodeContent(info BlobInfo, raw []byte) ([]byte, error) {
	switch info.Encoding {
	case "":
		return raw, nil
	case "zstd":
		r := contentDecoderPool.Get().(*zstd.Decoder)
		out, err := r.DecodeAll(raw, nil)
		contentDecoderPool.Put(r)
		if err != nil {
			return nil, err
		}
		return out, nil
	default:
		return nil, errors.New("unknown content encoding")
	}
}

func (s *Store) BlobInfo(ctx context.Context, hash Sum) (BlobInfo, error) {
	if hash.IsZero() {
		return BlobInfo{}, ErrNotFound
	}
	var info BlobInfo
	err := s.readerDB.QueryRowContext(ctx, `SELECT size, media_type, encoding FROM blobs WHERE hash = ?`, hash[:]).
		Scan(&info.Size, &info.MediaType, &info.Encoding)
	if errors.Is(err, sql.ErrNoRows) {
		return BlobInfo{}, ErrNotFound
	}
	return info, err
}

// ReadContent reads and decodes a stored node blob (max applies to the decoded size).
func (s *Store) ReadContent(ctx context.Context, fs *filestore.Store, hash Sum, max int64) ([]byte, BlobInfo, error) {
	info, err := s.BlobInfo(ctx, hash)
	if err != nil {
		return nil, info, err
	}
	if fs == nil {
		return nil, info, errors.New("filestore unavailable")
	}
	raw, err := fs.ReadAll(hash, 0)
	if err != nil {
		return nil, info, err
	}
	out, err := DecodeContent(info, raw)
	if err != nil {
		return nil, info, err
	}
	if max > 0 && int64(len(out)) > max {
		cut := int(max)
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = out[:cut]
	}
	return out, info, nil
}

var _ = bytes.MinRead
