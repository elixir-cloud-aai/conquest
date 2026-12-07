package main

import (
	"fmt"
	"log/slog"

	"github.com/anuragxxd/conquest/internal/config"
	"github.com/anuragxxd/conquest/internal/runfiles"
)

// newRunFiles returns the server of runs' logs and outputs, or nil if
// CONQUEST_RUN_FILES is off, authentication is off (no run owners to check)
// or the server can't read run objects (objects nil: no
// CONQUEST_S3_ENDPOINT), which it logs.
func newRunFiles(cfg *config.Config, runs runfiles.Runs, objects runfiles.Objects, log *slog.Logger) (*runfiles.Server, error) {
	if !cfg.RunFiles {
		return nil, nil
	}
	if !cfg.AuthEnabled {
		log.Warn("run files off: they need CONQUEST_AUTH_ENABLED to check run owners; WES responses name logs and outputs by s3:// URIs")
		return nil, nil
	}
	if objects == nil {
		log.Warn("run files off: they need CONQUEST_S3_ENDPOINT; WES responses name logs and outputs by s3:// URIs")
		return nil, nil
	}
	files, err := runfiles.New(runfiles.Config{
		BaseURL: cfg.PublicURL, Expiry: cfg.RunFilesURLExpiry, InlineMaxBytes: cfg.RunFilesInlineMaxBytes,
	}, runs, objects, log)
	if err != nil {
		return nil, fmt.Errorf("CONQUEST_PUBLIC_URL: %w", err)
	}
	if cfg.PublicURL == "" {
		log.Warn("run files: no CONQUEST_PUBLIC_URL (or CONQUEST_STORAGE_GATEWAY_URL): WES responses name logs and outputs by paths on this server, not absolute URLs")
	}
	log.Info("run files on: run logs and outputs are served to their callers", "public_url", cfg.PublicURL, "url_expiry", files.Expiry(), "inline_max_bytes", files.InlineMaxBytes())
	return files, nil
}
