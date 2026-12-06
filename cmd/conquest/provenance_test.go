package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/anuragxxd/conquest/internal/backend/routing"
	"github.com/anuragxxd/conquest/internal/config"
)

func TestNewTaskProvenance(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if a := newTaskProvenance(&config.Config{TaskProvenance: true}, nil, stubRuns{}, stubObjects{}, log); a != nil {
		t.Errorf("without remote endpoints: %v, want nil", a)
	}
	routed, err := routing.New(&routing.Config{GatewayID: "c"}, nil, nil, "conquest", nil, log)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		cfg     config.Config
		objects bool
		wantOff bool
	}{
		"on":         {cfg: config.Config{TaskProvenance: true}, objects: true},
		"off":        {cfg: config.Config{TaskProvenance: false}, objects: true, wantOff: true},
		"no storage": {cfg: config.Config{TaskProvenance: true}, wantOff: true},
	} {
		var a = newTaskProvenance(&tc.cfg, routed, stubRuns{}, nil, log)
		if tc.objects {
			a = newTaskProvenance(&tc.cfg, routed, stubRuns{}, stubObjects{}, log)
		}
		if a == nil || a.Off() != tc.wantOff {
			t.Errorf("%s: %v, want off %v", name, a, tc.wantOff)
		}
	}
}
