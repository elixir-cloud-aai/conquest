package wes

import (
	"strings"
	"testing"

	"github.com/anuragxxd/conquest/internal/domain"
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

	// without task info: as before
	r = newFilesRouterWith(t, files, nil)
	task = TaskLog{}
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if task.TesURI != "/ga4gh/tes/v1/tasks/" || task.SystemLogs != nil {
		t.Errorf("without task info: %+v", task)
	}
}
