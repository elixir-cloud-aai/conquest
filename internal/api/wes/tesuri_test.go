package wes

import (
	"testing"

	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/storage"
)

// uriOnlyFor describes tasks with a remote URI for remote task R only.
type uriOnlyFor struct{}

func (uriOnlyFor) DescribeTask(t *domain.Task) (string, []string, string, string) {
	if t.BackendRef == "R" {
		return "https://gw.example.org/ga4gh/tes/v1/tasks/R", nil, "", ""
	}
	return "", nil, "", ""
}

// With task info, tes_uri names Conquest's own TES path only for local
// tasks that were submitted: never for a task that no backend took.
func TestTesURINamesOnlyWhereTheTaskWasSent(t *testing.T) {
	h := &Handler{taskInfo: uriOnlyFor{}}
	for name, tc := range map[string]struct {
		task *domain.Task
		want string
	}{
		"remote":                   {&domain.Task{TESTaskID: "x", BackendName: "gw", BackendRef: "R"}, "https://gw.example.org/ga4gh/tes/v1/tasks/R"},
		"remote, never submitted":  {&domain.Task{TESTaskID: "x", BackendName: "protes"}, ""},
		"remote, unknown endpoint": {&domain.Task{TESTaskID: "x", BackendName: "gone", BackendRef: "G"}, ""},
		"no backend took it":       {&domain.Task{TESTaskID: "x"}, ""},
		"local":                    {&domain.Task{TESTaskID: "x", BackendRef: "job-x"}, "/ga4gh/tes/v1/tasks/x"},
	} {
		if got := h.taskLog(tc.task, nil, storage.Layout{}).TesURI; got != tc.want {
			t.Errorf("%s: tes_uri = %q, want %q", name, got, tc.want)
		}
	}
}
