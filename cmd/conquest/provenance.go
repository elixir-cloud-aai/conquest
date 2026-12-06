package main

import (
	"log/slog"

	"github.com/anuragxxd/conquest/internal/backend/routing"
	"github.com/anuragxxd/conquest/internal/config"
	"github.com/anuragxxd/conquest/internal/provenance"
)

// newTaskProvenance returns the attacher of remote tasks' provenance and
// describer of their task logs, or nil without task routing (no remote
// tasks). It fetches no records if CONQUEST_TASK_PROVENANCE is off or the
// server can't write run objects (objects nil: no CONQUEST_S3_ENDPOINT),
// or without run files (served false), the only way owners read records;
// it logs which.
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
	a := provenance.New(provenance.Config{Off: !cfg.TaskProvenance || !served}, endpoints, runs, objects, log)
	switch {
	case !cfg.TaskProvenance:
		log.Info("task provenance off (CONQUEST_TASK_PROVENANCE=false)")
	case !served:
		log.Warn("task provenance off: records reach run owners only through run files, which are off")
	case a.Off():
		log.Warn("task provenance off: it needs CONQUEST_S3_ENDPOINT to store records with their runs")
	default:
		log.Info("task provenance on: remote tasks' provenance is stored under their runs' outputs")
	}
	return a
}
