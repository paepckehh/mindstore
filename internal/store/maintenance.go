package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"

	"paepcke.de/mindstore/internal/filestore"
)

type MaintenanceConfig struct {
	BackupDir     string
	FileStore     *filestore.Store
	KeepSnapshots int
	TrashTTL      time.Duration
	Now           func() time.Time
}

type StepResult struct {
	Name       string `json:"name"`
	OK         bool   `json:"ok"`
	DurationMS int64  `json:"duration_ms"`
	Detail     string `json:"detail,omitempty"`
}

type MaintenanceReport struct {
	StartedAt   time.Time              `json:"started_at"`
	DurationMS  int64                  `json:"duration_ms"`
	Steps       []StepResult           `json:"steps"`
	Snapshot    string                 `json:"snapshot,omitempty"`
	TrashPurged int                    `json:"trash_purged"`
	Scrub       *filestore.ScrubReport `json:"scrub,omitempty"`
}

type maintState struct {
	mu       sync.Mutex
	last     *MaintenanceReport
	lastDone time.Time
}

var maintStateMu sync.Mutex
var maintStates = map[*Store]*maintState{}

func maintStateOf(s *Store) *maintState {
	maintStateMu.Lock()
	defer maintStateMu.Unlock()
	m := maintStates[s]
	if m == nil {
		m = &maintState{}
		maintStates[s] = m
	}
	return m
}

func (s *Store) LastMaintenance() *MaintenanceReport {
	ms := maintStateOf(s)
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.last == nil {
		return nil
	}
	cp := *ms.last
	return &cp
}

func (s *Store) RunMaintenance(ctx context.Context, cfg MaintenanceConfig) (*MaintenanceReport, error) {
	ms := maintStateOf(s)
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.KeepSnapshots <= 0 {
		cfg.KeepSnapshots = 14
	}
	if cfg.TrashTTL <= 0 {
		cfg.TrashTTL = 30 * 24 * time.Hour
	}
	start := cfg.Now().UTC()
	rep := &MaintenanceReport{StartedAt: start}
	step := func(name string, fn func() (string, error)) bool {
		t0 := time.Now()
		detail, err := fn()
		res := StepResult{Name: name, OK: err == nil, DurationMS: time.Since(t0).Milliseconds(), Detail: detail}
		if err != nil {
			res.OK = false
			res.Detail = err.Error()
			slog.Error("maintenance step failed", "step", name, "error", err)
		}
		rep.Steps = append(rep.Steps, res)
		return err == nil
	}

	resume, err := s.writer.Pause(ctx)
	if err != nil {
		return nil, fmt.Errorf("quiesce: %w", err)
	}
	defer resume()
	rep.Steps = append(rep.Steps, StepResult{Name: "quiesce", OK: true})

	step("integrity", func() (string, error) {
		rows, err := s.writerDB.QueryContext(ctx, `PRAGMA integrity_check`)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return "", err
			}
			lines = append(lines, v)
		}
		if err := rows.Err(); err != nil {
			return "", err
		}
		joined := strings.Join(lines, "; ")
		if joined != "ok" {
			return joined, errors.New("integrity check failed: " + joined)
		}
		return "ok", nil
	})

	var tempDB string
	releaseTemp := func() {
		if tempDB != "" {
			_ = os.Remove(tempDB)
			_ = os.Remove(tempDB + "-wal")
			_ = os.Remove(tempDB + "-shm")
			tempDB = ""
		}
	}
	defer releaseTemp()

	if cfg.BackupDir != "" {
		step("snapshot", func() (string, error) {
			if err := os.MkdirAll(cfg.BackupDir, 0o700); err != nil {
				return "", err
			}
			if _, err := s.writerDB.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
				return "", err
			}
			base := "mindstore-" + start.Format("20060102") + ".db"
			final := filepath.Join(cfg.BackupDir, base+".zst")
			tempDB = filepath.Join(cfg.BackupDir, fmt.Sprintf(".%s.%d.tmp", base, start.UnixNano()))
			_ = os.Remove(tempDB)
			if _, err := s.writerDB.ExecContext(ctx, `VACUUM INTO ?`, tempDB); err != nil {
				return "", err
			}
			if err := os.Chmod(tempDB, 0o600); err != nil {
				return "", err
			}
			if err := verifySQLiteCopy(ctx, tempDB); err != nil {
				return "", err
			}
			zstTmp := final + ".tmp"
			_ = os.Remove(zstTmp)
			if err := compressFile(tempDB, zstTmp); err != nil {
				return "", err
			}
			if err := os.Chmod(zstTmp, 0o600); err != nil {
				return "", err
			}
			if err := verifyZstdCopy(zstTmp, tempDB); err != nil {
				return "", err
			}
			if err := os.Rename(zstTmp, final); err != nil {
				return "", err
			}
			rep.Snapshot = final
			releaseTemp()
			return final, nil
		})

		step("rotate", func() (string, error) {
			entries, err := os.ReadDir(cfg.BackupDir)
			if err != nil {
				return "", err
			}
			var names []string
			for _, e := range entries {
				if !e.IsDir() && strings.HasPrefix(e.Name(), "mindstore-") && strings.HasSuffix(e.Name(), ".db.zst") {
					names = append(names, e.Name())
				}
			}
			sort.Sort(sort.Reverse(sort.StringSlice(names)))
			removed := 0
			for i := cfg.KeepSnapshots; i < len(names); i++ {
				if err := os.Remove(filepath.Join(cfg.BackupDir, names[i])); err == nil {
					removed++
				}
			}
			return fmt.Sprintf("kept %d removed %d", min(len(names), cfg.KeepSnapshots), removed), nil
		})
	} else {
		rep.Steps = append(rep.Steps, StepResult{Name: "snapshot", OK: false, Detail: "backup dir not configured"})
	}

	step("trash_purge", func() (string, error) {
		cutoff := start.Add(-cfg.TrashTTL).UnixNano()
		tx, err := s.writerDB.BeginTx(ctx, nil)
		if err != nil {
			return "", err
		}
		defer tx.Rollback()
		rows, err := tx.QueryContext(ctx, `SELECT id FROM trash WHERE deleted_at < ?`, cutoff)
		if err != nil {
			return "", err
		}
		var ids []string
		for rows.Next() {
			var id []byte
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return "", err
			}
			ids = append(ids, hex.EncodeToString(id))
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", err
		}
		rows.Close()
		purged := 0
		for _, h := range ids {
			b, err := hex.DecodeString(h)
			if err != nil || len(b) != 16 {
				continue
			}
			var id [16]byte
			copy(id[:], b)
			cnt, err := purgeTrashRowTx(tx, uuidFrom16(id))
			if err != nil {
				return "", err
			}
			purged += cnt
		}
		if err := tx.Commit(); err != nil {
			return "", err
		}
		rep.TrashPurged = purged
		return fmt.Sprintf("purged %d rows / %d nodes", len(ids), purged), nil
	})

	step("optimize", func() (string, error) {
		if _, err := s.writerDB.ExecContext(ctx, `ANALYZE`); err != nil {
			return "", err
		}
		if _, err := s.writerDB.ExecContext(ctx, `PRAGMA optimize`); err != nil {
			return "", err
		}
		return "analyzed", nil
	})

	step("scrub", func() (string, error) {
		if cfg.FileStore == nil {
			return "filestore not configured", nil
		}
		known, err := s.ListBlobs(ctx)
		if err != nil {
			return "", err
		}
		sr := cfg.FileStore.Scrub(known)
		rep.Scrub = &sr
		sc := rep.Scrub
		return fmt.Sprintf("checked %d damaged %d missing %d orphan %d", sc.Checked, len(sc.Damaged), len(sc.Missing), len(sc.Orphan)), nil
	})

	rep.DurationMS = time.Since(start).Milliseconds()
	cp := *rep
	ms.last = &cp
	ms.lastDone = start
	return rep, nil
}

func uuidFrom16(b [16]byte) uuid.UUID {
	var u uuid.UUID
	copy(u[:], b[:])
	return u
}

func verifySQLiteCopy(ctx context.Context, path string) error {
	dsn := "file:" + filepath.ToSlash(path) + "?mode=ro&immutable=1"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&res); err != nil {
		return err
	}
	if res != "ok" {
		return errors.New("snapshot quick_check failed: " + res)
	}
	return nil
}

func compressFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	w, err := zstd.NewWriter(out, zstd.WithEncoderLevel(zstd.SpeedUltraCompression))
	if err != nil {
		_ = out.Close()
		return err
	}
	if _, err := io.Copy(w, in); err != nil {
		_ = w.Close()
		_ = out.Close()
		return err
	}
	if err := w.Close(); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func verifyZstdCopy(zstPath, srcPath string) error {
	want, err := fileSHA256(srcPath)
	if err != nil {
		return err
	}
	f, err := os.Open(zstPath)
	if err != nil {
		return err
	}
	defer f.Close()
	r, err := zstd.NewReader(f)
	if err != nil {
		return err
	}
	defer r.Close()
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return errors.New("zstd snapshot verification mismatch")
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
