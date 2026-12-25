// mindstore: one static Go binary for a public-read, auth-write mind-space tree.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"paepcke.de/mindstore/internal/agent"
	"paepcke.de/mindstore/internal/auth"
	"paepcke.de/mindstore/internal/config"
	"paepcke.de/mindstore/internal/enrich"
	"paepcke.de/mindstore/internal/filestore"
	"paepcke.de/mindstore/internal/ocr"
	"paepcke.de/mindstore/internal/realtime"
	"paepcke.de/mindstore/internal/search"
	"paepcke.de/mindstore/internal/server"
	"paepcke.de/mindstore/internal/store"
	"paepcke.de/mindstore/internal/version"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)
	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.FromEnv()
	if err != nil {
		logger.Error("invalid configuration", "error", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(cfg.DBDir, 0o755); err != nil {
		logger.Error("cannot create DB dir", "dir", cfg.DBDir, "error", err)
		os.Exit(1)
	}
	st, err := store.Open(cfg.DBPath(), cfg.IdxDir)
	if err != nil {
		logger.Error("cannot open database", "path", cfg.DBPath(), "error", err)
		os.Exit(1)
	}
	defer st.Close()
	fst, err := filestore.New(cfg.StoreDir)
	if err != nil {
		logger.Error("cannot open filestore", "dir", cfg.StoreDir, "error", err)
		os.Exit(1)
	}
	a, err := auth.New(rootCtx, auth.Config{
		Issuer: cfg.OIDCIssuer, ClientID: cfg.OIDCClientID, ClientSecret: cfg.OIDCClientSecret,
		RedirectURL: cfg.OIDCRedirectURL, AdminGroup: cfg.OIDCAdminGroup,
		ProviderName: cfg.OIDCProviderName, SessionKey: cfg.SessionKey, SecureCookies: cfg.SecureCookies(),
	})
	if err != nil {
		logger.Error("auth setup failed", "error", err)
		os.Exit(1)
	}
	var ag *agent.Client
	if cfg.AgentConfigured() {
		ag, err = agent.New(agent.Config{URL: cfg.AgentURL, Token: cfg.AgentToken, Model: cfg.AgentModel})
		if err != nil {
			logger.Error("agent setup failed", "error", err)
			os.Exit(1)
		}
	}
	hubs := realtime.NewManager()
	defer hubs.Close()
	server.WirePublisher(st, hubs)
	idx := search.New(st, fst, logger)
	if err := idx.Start(rootCtx); err != nil {
		logger.Error("search index setup failed", "error", err)
		os.Exit(1)
	}
	enr := enrich.New(st, fst, logger, false)
	enr.Start(rootCtx)
	ocrEngine := ocr.New(ocr.Config{
		LLMURL: cfg.OCRURL, LLMToken: cfg.OCRToken, LLMModel: cfg.OCRModel, Lang: cfg.OCRLang,
	})
	srv, err := server.New(cfg, st, fst, a, hubs, ag, idx, enr, ocrEngine, logger)
	if err != nil {
		logger.Error("server setup failed", "error", err)
		os.Exit(1)
	}
	httpServer := &http.Server{
		Addr:              cfg.BindAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go maintenanceLoop(rootCtx, st, cfg, fst, logger)
	serveErr := make(chan error, 1)
	go func() {
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()
	logger.Info("mindstore starting",
		"version", version.Version,
		"listen", cfg.BindAddr,
		"db", cfg.DBPath(),
		"store", cfg.StoreDir,
		"idx", cfg.IdxDir,
		"auth_provider", cfg.OIDCProviderName,
		"auth_configured", a.Configured(),
		"agent_configured", ag != nil,
		"ocr", ocrEngine.Status(),
		"debug", cfg.Debug)
	select {
	case err := <-serveErr:
		logger.Error("http server failed", "error", err)
		os.Exit(1)
	case <-rootCtx.Done():
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)
	logger.Info("mindstore stopped", "version", version.Version)
}

func maintenanceLoop(ctx context.Context, st *store.Store, cfg *config.Config, fst *filestore.Store, logger *slog.Logger) {
	for {
		now := time.Now().UTC()
		next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		mctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		rep, err := st.RunMaintenance(mctx, store.MaintenanceConfig{BackupDir: cfg.DBBackupDir, FileStore: fst, TrashTTL: cfg.TrashTTL})
		cancel()
		if err != nil {
			logger.Error("maintenance failed", "error", err)
			continue
		}
		logger.Info("maintenance done", "snapshot", rep.Snapshot, "duration_ms", rep.DurationMS, "trash_purged", rep.TrashPurged)
		fmt.Fprintf(os.Stderr, "")
	}
}
