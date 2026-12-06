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
	"github.com/anuragxxd/conquest/internal/storage"
)

// taskInfo describes every task as remote task R at gw, with a provenance
// record under the run's outputs.
type taskInfo struct{ key string }

func (ti taskInfo) DescribeTask(t *domain.Task) (string, []string, string) {
	return "https://gw.example.org/ga4gh/tes/v1/tasks/R", []string{"state: " + string(t.State), "endpoint: gw"}, ti.key
}

// With task info, task logs point to the remote task and its provenance;
// without, they stay as they were.
func TestTaskLogsDescribeRemoteTasks(t *testing.T) {
	files := &fakeFiles{}
	r := newFilesRouterWith(t, files, taskInfo{key: "outputs/provenance/t1/attempt-001.json"})
	var task TaskLog
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	want := "state: |endpoint: gw|provenance: https://files/outputs/provenance/t1/attempt-001.json"
	if task.TesURI != "https://gw.example.org/ga4gh/tes/v1/tasks/R" || strings.Join(task.SystemLogs, "|") != want {
		t.Errorf("task log %+v, want tes_uri at gw and system logs %q", task, want)
	}
	var tasks TaskListResponse
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks", &tasks)
	if len(tasks.TaskLogs) != 1 || tasks.TaskLogs[0].TesURI != task.TesURI {
		t.Errorf("task list %+v", tasks.TaskLogs)
	}

	// no record: no provenance line
	r = newFilesRouterWith(t, files, taskInfo{})
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if strings.Join(task.SystemLogs, "|") != "state: |endpoint: gw" {
		t.Errorf("without a record: %q", task.SystemLogs)
	}

	// without run files: no provenance line (only run files check owners)
	r = newFilesRouterWith(t, nil, taskInfo{key: "outputs/provenance/t1/attempt-001.json"})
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
// name no provenance record, and say that the data is gone.
func TestTaskLogsOfDeletedRunData(t *testing.T) {
	ctrl := controller.NewRunController(&deletedRun{}, &tasksOfRun{}, &wesEventStoreStub{},
		storage.Layout{Bucket: "conquest", Version: "v1"}, adapter.NewRegistry(),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := NewHandler(ctrl)
	h.SetFiles(&fakeFiles{})
	h.SetTaskInfo(taskInfo{key: "outputs/provenance/t1/attempt-001.json"})
	r := chi.NewRouter()
	h.Routes(r)
	var task TaskLog
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	logs := strings.Join(task.SystemLogs, "|")
	if !strings.HasPrefix(logs, "state: |endpoint: gw|") || strings.Contains(logs, "provenance:") ||
		!strings.Contains(logs, "deleted") || task.Stdout != "" {
		t.Errorf("task log %+v", task)
	}
}
