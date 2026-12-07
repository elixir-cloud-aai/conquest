package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/anuragxxd/conquest/internal/config"
	"github.com/anuragxxd/conquest/internal/tasklogs"
)

func TestNewTaskLogs(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, tc := range map[string]struct {
		cfg     config.Config
		objects tasklogs.Objects
		noFiles bool
		wantOff bool
	}{
		"on":         {cfg: config.Config{TaskLogs: true}, objects: stubObjects{}},
		"off":        {cfg: config.Config{TaskLogs: false}, objects: stubObjects{}, wantOff: true},
		"no storage": {cfg: config.Config{TaskLogs: true}, wantOff: true},
		"no files":   {cfg: config.Config{TaskLogs: true}, objects: stubObjects{}, noFiles: true, wantOff: true},
	} {
		s := newTaskLogs(&tc.cfg, stubRuns{}, tc.objects, !tc.noFiles, log)
		if s == nil || s.Off() != tc.wantOff {
			t.Errorf("%s: %v, want off %v", name, s, tc.wantOff)
		}
	}
}
