package wes

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/anuragxxd/conquest/internal/adapter"
	"github.com/anuragxxd/conquest/internal/controller"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/repository"
	"github.com/anuragxxd/conquest/internal/storage"
)

// taskInfo describes every task as remote task R at gw, with provenance
// and usage records under the run's outputs.
type taskInfo struct{ key, usage string }

func (ti taskInfo) DescribeTask(t *domain.Task) (string, []string, string, string) {
	return "https://gw.example.org/ga4gh/tes/v1/tasks/R", []string{"state: " + string(t.State), "endpoint: gw"}, ti.key, ti.usage
}

// digestInfo also knows the records' digests.
type digestInfo struct {
	taskInfo
	provenance, usage string
}

func (d digestInfo) RecordDigests(*domain.Task) (string, string) { return d.provenance, d.usage }

// Task logs give each record's digest next to its URL, where known.
func TestTaskLogsGiveRecordDigests(t *testing.T) {
	files := &fakeFiles{}
	keys := taskInfo{"outputs/provenance/t1/attempt-001.json", "outputs/usage/t1/attempt-001.json"}
	p, u := strings.Repeat("a", 64), strings.Repeat("b", 64)
	var task TaskLog
	getJSON(t, newFilesRouterWith(t, files, digestInfo{keys, p, u}), "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	want := "state: |endpoint: gw|provenance: https://files/outputs/provenance/t1/attempt-001.json|provenance sha256: " + p +
		"|usage: https://files/outputs/usage/t1/attempt-001.json|usage sha256: " + u
	if got := strings.Join(task.SystemLogs, "|"); got != want {
		t.Errorf("system logs %q, want %q", got, want)
	}

	// a digest without its record: no line
	getJSON(t, newFilesRouterWith(t, files, digestInfo{taskInfo{}, p, u}), "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if got := strings.Join(task.SystemLogs, "|"); got != "state: |endpoint: gw" {
		t.Errorf("without records: %q", got)
	}

	// a record without its digest: only its URL
	getJSON(t, newFilesRouterWith(t, files, digestInfo{keys, "", u}), "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if got := strings.Join(task.SystemLogs, "|"); strings.Contains(got, "provenance sha256") || !strings.Contains(got, "usage sha256: "+u) {
		t.Errorf("without the provenance digest: %q", got)
	}
}

// With task info, task logs point to the remote task and its records;
// without, they stay as they were.
func TestTaskLogsDescribeRemoteTasks(t *testing.T) {
	files := &fakeFiles{}
	r := newFilesRouterWith(t, files, taskInfo{"outputs/provenance/t1/attempt-001.json", "outputs/usage/t1/attempt-001.json"})
	var task TaskLog
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	want := "state: |endpoint: gw|provenance: https://files/outputs/provenance/t1/attempt-001.json" +
		"|usage: https://files/outputs/usage/t1/attempt-001.json"
	if task.TesURI != "https://gw.example.org/ga4gh/tes/v1/tasks/R" || strings.Join(task.SystemLogs, "|") != want {
		t.Errorf("task log %+v, want tes_uri at gw and system logs %q", task, want)
	}
	var tasks TaskListResponse
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks", &tasks)
	if len(tasks.TaskLogs) != 1 || tasks.TaskLogs[0].TesURI != task.TesURI {
		t.Errorf("task list %+v", tasks.TaskLogs)
	}

	// no record: no line for it
	r = newFilesRouterWith(t, files, taskInfo{})
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if strings.Join(task.SystemLogs, "|") != "state: |endpoint: gw" {
		t.Errorf("without a record: %q", task.SystemLogs)
	}

	// without run files: no line for it (only run files check owners)
	r = newFilesRouterWith(t, nil, taskInfo{"outputs/provenance/t1/attempt-001.json", "outputs/usage/t1/attempt-001.json"})
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if strings.Join(task.SystemLogs, "|") != "state: |endpoint: gw" {
		t.Errorf("without run files: %q", task.SystemLogs)
	}

	// without task info: as before
	r = newFilesRouterWith(t, files, nil)
	task = TaskLog{}
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if task.TesURI != "/ga4gh/tes/v1/tasks/" || task.SystemLogs != nil {
		t.Errorf("without task info: %+v", task)
	}
}

// deletedRun is run a, whose data retention deleted.
type deletedRun struct{ wdlRunInOwnBucket }

func (deletedRun) Get(ctx context.Context, runID string) (*domain.Run, error) {
	run, _ := wdlRunInOwnBucket{}.Get(ctx, runID)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	run.DataDeletedAt = &at
	return run, nil
}

// After the run's data was deleted, task logs still describe the task but
// name no records, and say that the data is gone.
func TestTaskLogsOfDeletedRunData(t *testing.T) {
	ctrl := controller.NewRunController(&deletedRun{}, &tasksOfRun{}, &wesEventStoreStub{},
		storage.Layout{Bucket: "conquest", Version: "v1"}, adapter.NewRegistry(),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := NewHandler(ctrl)
	h.SetFiles(&fakeFiles{})
	h.SetTaskInfo(taskInfo{"outputs/provenance/t1/attempt-001.json", "outputs/usage/t1/attempt-001.json"})
	r := chi.NewRouter()
	h.Routes(r)
	var task TaskLog
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	logs := strings.Join(task.SystemLogs, "|")
	if !strings.HasPrefix(logs, "state: |endpoint: gw|") || strings.Contains(logs, "provenance:") || strings.Contains(logs, "usage:") ||
		!strings.Contains(logs, "deleted") || task.Stdout != "" {
		t.Errorf("task log %+v", task)
	}
}

// executorLogs names the same stored output of every task.
type executorLogs struct {
	stdout, stderr string
	logs           []string
}

func (e executorLogs) TaskLogs(*domain.Task) (string, string, []string) {
	return e.stdout, e.stderr, e.logs
}

// Task logs name the task's stdout and stderr only where they were stored,
// by their run-files URLs, and say why they weren't; never after the run's
// data was deleted.
func TestTaskLogsNameStoredExecutorLogs(t *testing.T) {
	newRouter := func(runs repository.RunStore, el ExecutorLogs, info TaskInfo) chi.Router {
		ctrl := controller.NewRunController(runs, &tasksOfRun{}, &wesEventStoreStub{},
			storage.Layout{Bucket: "conquest", Version: "v1"}, adapter.NewRegistry(),
			slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctrl.SetRunObjects(outputsInRunBucket{})
		h := NewHandler(ctrl)
		h.SetFiles(&fakeFiles{})
		if info != nil {
			h.SetTaskInfo(info)
		}
		if el != nil {
			h.SetExecutorLogs(el)
		}
		r := chi.NewRouter()
		h.Routes(r)
		return r
	}
	stored := executorLogs{
		stdout: "logs/tasks/t1/attempt-001/executor-0.stdout.log",
		stderr: "logs/tasks/t1/attempt-001/executor-0.stderr.log",
	}

	var task TaskLog
	getJSON(t, newRouter(&wdlRunInOwnBucket{}, stored, taskInfo{}), "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if task.Stdout != "https://files/"+stored.stdout || task.Stderr != "https://files/"+stored.stderr {
		t.Errorf("stored: task log %+v", task)
	}

	task = TaskLog{}
	getJSON(t, newRouter(&wdlRunInOwnBucket{}, executorLogs{stdout: stored.stdout}, nil), "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if task.Stdout != "https://files/"+stored.stdout || task.Stderr != "" {
		t.Errorf("stdout only: task log %+v", task)
	}

	task = TaskLog{}
	failed := executorLogs{logs: []string{"executor logs not stored: run storage unavailable"}}
	getJSON(t, newRouter(&wdlRunInOwnBucket{}, failed, taskInfo{}), "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if task.Stdout != "" || task.Stderr != "" ||
		strings.Join(task.SystemLogs, "|") != "state: |endpoint: gw|executor logs not stored: run storage unavailable" {
		t.Errorf("not stored: task log %+v", task)
	}

	task = TaskLog{}
	getJSON(t, newRouter(&deletedRun{}, stored, nil), "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if task.Stdout != "" || task.Stderr != "" || !strings.Contains(strings.Join(task.SystemLogs, "|"), "deleted") {
		t.Errorf("deleted run data: task log %+v", task)
	}
}
