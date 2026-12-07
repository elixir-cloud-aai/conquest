package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/anuragxxd/conquest/internal/config"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/runbucket"
	"github.com/anuragxxd/conquest/internal/runfiles"
	"github.com/anuragxxd/conquest/internal/storage"
)

type stubRuns struct{}

func (stubRuns) Run(context.Context, string) (*domain.Run, error) { return nil, nil }
func (stubRuns) LayoutOf(*domain.Run) storage.Layout              { return storage.Layout{} }

type stubObjects struct{}

func (stubObjects) Client(context.Context, string) (string, runbucket.Client, error) {
	return "", nil, nil
}
func (stubObjects) PresignClient(context.Context, string) (string, runbucket.Client, error) {
	return "", nil, nil
}

func TestNewRunFiles(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if f, err := newRunFiles(&config.Config{RunFiles: false}, stubRuns{}, stubObjects{}, log); f != nil || err != nil {
		t.Errorf("off: %v, %v; want nil, nil", f, err)
	}
	if f, err := newRunFiles(&config.Config{RunFiles: true, PublicURL: "https://conquest.example.org"}, stubRuns{}, stubObjects{}, log); f != nil || err != nil {
		t.Errorf("without authentication: %v, %v; want nil, nil", f, err)
	}
	if f, err := newRunFiles(&config.Config{RunFiles: true, AuthEnabled: true}, stubRuns{}, nil, log); f != nil || err != nil {
		t.Errorf("without S3: %v, %v; want nil, nil", f, err)
	}
	if _, err := newRunFiles(&config.Config{RunFiles: true, AuthEnabled: true, PublicURL: "conquest.example.org"}, stubRuns{}, stubObjects{}, log); err == nil {
		t.Error("bad public URL: no error")
	}
	if f, err := newRunFiles(&config.Config{RunFiles: true, AuthEnabled: true, PublicURL: "https://conquest.example.org"}, stubRuns{}, stubObjects{}, log); f == nil || err != nil {
		t.Errorf("on: %v, %v; want a server", f, err)
	}
	if f, err := newRunFiles(&config.Config{RunFiles: true, AuthEnabled: true, RunFilesURLExpiry: 2 * time.Minute}, stubRuns{}, stubObjects{}, log); err != nil || f.Expiry() != 2*time.Minute {
		t.Errorf("expiry: %v, %v; want a server presigning for 2m", f, err)
	}
}

// CONQUEST_RUN_FILES_INLINE_MAX_BYTES reaches the server; unset, it caps at
// the package default.
func TestRunFilesInlineMaxBytes(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for set, want := range map[int64]int64{0: runfiles.DefaultInlineMaxBytes, 1 << 20: 1 << 20} {
		f, err := newRunFiles(&config.Config{RunFiles: true, AuthEnabled: true, RunFilesInlineMaxBytes: set}, stubRuns{}, stubObjects{}, log)
		if err != nil || f.InlineMaxBytes() != want {
			t.Errorf("%d: %v, %v; want a server capping inline answers at %d", set, f, err, want)
		}
	}
}

// The config cap of CONQUEST_RUN_FILES_INLINE_MAX_BYTES is the run files
// cap.
func TestRunFilesInlineCap(t *testing.T) {
	if config.MaxRunFilesInlineMaxBytes != runfiles.MaxInlineMaxBytes {
		t.Fatalf("config %d, runfiles %d", config.MaxRunFilesInlineMaxBytes, runfiles.MaxInlineMaxBytes)
	}
}

// The config cap of CONQUEST_RUN_FILES_URL_EXPIRY is the run files cap.
func TestRunFilesExpiryCap(t *testing.T) {
	if config.MaxRunFilesURLExpiry != runfiles.MaxExpiry {
		t.Fatalf("config %s, runfiles %s", config.MaxRunFilesURLExpiry, runfiles.MaxExpiry)
	}
}
