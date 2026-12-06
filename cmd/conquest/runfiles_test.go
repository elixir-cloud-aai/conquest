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

// The config cap of CONQUEST_RUN_FILES_URL_EXPIRY is the run files cap.
func TestRunFilesExpiryCap(t *testing.T) {
	if config.MaxRunFilesURLExpiry != runfiles.MaxExpiry {
		t.Fatalf("config %s, runfiles %s", config.MaxRunFilesURLExpiry, runfiles.MaxExpiry)
	}
}
