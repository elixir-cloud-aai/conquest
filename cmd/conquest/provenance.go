package main

import (
	"log/slog"

	"github.com/anuragxxd/conquest/internal/backend/routing"
	"github.com/anuragxxd/conquest/internal/config"
	"github.com/anuragxxd/conquest/internal/provenance"
)

// newTaskProvenance returns the attacher of remote tasks' provenance and
// usage and describer of their task logs, or nil without task routing (no
// remote tasks). It fetches no provenance if CONQUEST_TASK_PROVENANCE is
// off, no usage if CONQUEST_TASK_USAGE is off, and neither if the server
// can't write run objects (objects nil: no CONQUEST_S3_ENDPOINT) or without
// run files (served false), the only way owners read records; it logs which.
func newTaskProvenance(cfg *config.Config, routed *routing.Backend, runs provenance.Runs, objects provenance.Objects, served bool, log *slog.Logger) *provenance.Attacher {
	if routed == nil {
		return nil
	}
	endpoints := func(name string) (provenance.Endpoint, bool) {
		ep, ok := routed.Remote(name)
		if !ok {
			return nil, false
		}
		return ep, true
	}
	a := provenance.New(provenance.Config{
		Off:      !cfg.TaskProvenance || !served,
		UsageOff: !cfg.TaskUsage || !served,
	}, endpoints, runs, objects, log)
	for _, r := range []struct {
		name, env string
		on, off   bool
	}{
		{"provenance", "CONQUEST_TASK_PROVENANCE", cfg.TaskProvenance, a.Off()},
		{"usage", "CONQUEST_TASK_USAGE", cfg.TaskUsage, a.UsageOff()},
	} {
		switch {
		case !r.on:
			log.Info("task " + r.name + " off (" + r.env + "=false)")
		case !served:
			log.Warn("task " + r.name + " off: records reach run owners only through run files, which are off")
		case r.off:
			log.Warn("task " + r.name + " off: it needs CONQUEST_S3_ENDPOINT to store records with their runs")
		default:
			log.Info("task " + r.name + " on: remote tasks' " + r.name + " is stored under their runs' outputs")
		}
	}
	return a
}
