package main

import (
	"log/slog"

	"github.com/anuragxxd/conquest/internal/config"
	"github.com/anuragxxd/conquest/internal/tasklogs"
)

// newTaskLogs returns the store of tasks' executor output and namer of
// their stored stdout and stderr in task logs. It stores nothing if
// CONQUEST_TASK_LOGS is off or the server can't write run objects
// (objects nil: no CONQUEST_S3_ENDPOINT), or without run files (served
// false), the only way owners read the output; it logs which.
func newTaskLogs(cfg *config.Config, runs tasklogs.Runs, objects tasklogs.Objects, served bool, log *slog.Logger) *tasklogs.Store {
	s := tasklogs.New(tasklogs.Config{Off: !cfg.TaskLogs || !served}, runs, objects, log)
	switch {
	case !cfg.TaskLogs:
		log.Info("task logs off (CONQUEST_TASK_LOGS=false)")
	case !served:
		log.Warn("task logs off: they reach run owners only through run files, which are off")
	case s.Off():
		log.Warn("task logs off: they need CONQUEST_S3_ENDPOINT to be stored with their runs")
	default:
		log.Info("task logs on: executors' output reported by backends is stored under their runs' logs")
	}
	return s
}
