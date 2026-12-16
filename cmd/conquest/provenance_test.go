package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/anuragxxd/conquest/internal/backend/routing"
	"github.com/anuragxxd/conquest/internal/config"
	"github.com/anuragxxd/conquest/internal/provenance"
)

func TestNewTaskProvenance(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if a := newTaskProvenance(&config.Config{TaskProvenance: true, TaskUsage: true}, nil, stubRuns{}, stubObjects{}, true, log); a != nil {
		t.Errorf("without remote endpoints: %v, want nil", a)
	}
	routed, err := routing.New(&routing.Config{GatewayID: "c"}, nil, nil, "conquest", nil, log)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		cfg     config.Config
		objects provenance.Objects
		noFiles bool
		// provenance off, usage off
		wantOff, wantUsageOff bool
	}{
		"on":         {cfg: config.Config{TaskProvenance: true, TaskUsage: true}, objects: stubObjects{}},
		"off":        {cfg: config.Config{TaskUsage: true}, objects: stubObjects{}, wantOff: true},
		"usage off":  {cfg: config.Config{TaskProvenance: true}, objects: stubObjects{}, wantUsageOff: true},
		"no storage": {cfg: config.Config{TaskProvenance: true, TaskUsage: true}, wantOff: true, wantUsageOff: true},
		"no files":   {cfg: config.Config{TaskProvenance: true, TaskUsage: true}, objects: stubObjects{}, noFiles: true, wantOff: true, wantUsageOff: true},
	} {
		a := newTaskProvenance(&tc.cfg, routed, stubRuns{}, tc.objects, !tc.noFiles, log)
		if a == nil || a.Off() != tc.wantOff || a.UsageOff() != tc.wantUsageOff {
			t.Errorf("%s: %v, want off %v, usage off %v", name, a, tc.wantOff, tc.wantUsageOff)
		}
	}
}
