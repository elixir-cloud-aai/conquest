package wes

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/anuragxxd/conquest/internal/adapter"
	"github.com/anuragxxd/conquest/internal/controller"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/runbucket"
	"github.com/anuragxxd/conquest/internal/storage"
)

// fakeFiles names every s3:// URI in the run's bucket https://files/<key>
// and records the requests it serves.
type fakeFiles struct{ served []string }

func (f *fakeFiles) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.served = append(f.served, r.URL.Path)
	w.WriteHeader(http.StatusFound)
}

func (f *fakeFiles) URL(run *domain.Run, layout storage.Layout, uri string) string {
	key, ok := strings.CutPrefix(uri, "s3://"+layout.Bucket+"/"+layout.RunRoot(run.RunID))
	if !ok || strings.HasSuffix(key, "/") {
		return uri
	}
	return "https://files/" + key
}

// wdlRunInOwnBucket is WDL run a, complete, in its own bucket run-a.
type wdlRunInOwnBucket struct{ wesRunStoreStub }

func (wdlRunInOwnBucket) Get(_ context.Context, runID string) (*domain.Run, error) {
	return &domain.Run{RunID: runID, State: domain.StateComplete, WorkflowEngine: "wdl",
		RunRootURI: "s3://run-" + runID + "/v1/workflow-runs/" + runID + "/"}, nil
}

// workflowOutputs holds run a's workflow outputs JSON.
type workflowOutputs struct{ runbucket.Client }

func (workflowOutputs) Get(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(`{
  "hello.greeting": "s3://run-a/v1/workflow-runs/a/outputs/files/greeting.txt",
  "hello.dir": "s3://run-a/v1/workflow-runs/a/outputs/files/dir/",
  "hello.n": 3,
  "hello.list": ["s3://run-a/v1/workflow-runs/a/outputs/files/x.txt", "plain"],
  "hello.nested": {"f": "s3://run-a/v1/workflow-runs/a/outputs/files/y.txt", "b": true, "z": null}
}`)), nil
}

type outputsInRunBucket struct{}

func (outputsInRunBucket) Client(context.Context, string) (string, runbucket.Client, error) {
	return "run-a", workflowOutputs{}, nil
}

func newFilesRouter(t *testing.T, files Files) chi.Router {
	t.Helper()
	return newFilesRouterWith(t, files, nil)
}

func newFilesRouterWith(t *testing.T, files Files, info TaskInfo) chi.Router {
	t.Helper()
	ctrl := controller.NewRunController(&wdlRunInOwnBucket{}, &tasksOfRun{}, &wesEventStoreStub{},
		storage.Layout{Bucket: "conquest", Version: "v1"}, adapter.NewRegistry(),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctrl.SetRunObjects(outputsInRunBucket{})
	h := NewHandler(ctrl)
	if files != nil {
		h.SetFiles(files)
	}
	if info != nil {
		h.SetTaskInfo(info)
	}
	r := chi.NewRouter()
	h.Routes(r)
	return r
}

func getJSON(t *testing.T, r http.Handler, path string, into any) {
	t.Helper()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
		t.Fatal(err)
	}
}

// With run files, WES responses name logs and output files by their files
// URLs instead of s3:// URIs, and the files route is served.
func TestRunFilesNameLogsAndOutputsByURL(t *testing.T) {
	files := &fakeFiles{}
	r := newFilesRouter(t, files)

	var run RunLog
	getJSON(t, r, "/ga4gh/wes/v1/runs/a", &run)
	if run.RunLog == nil || run.RunLog.Stdout != "https://files/logs/run.log" {
		t.Errorf("run log = %+v, want stdout https://files/logs/run.log", run.RunLog)
	}
	var outputs map[string]any
	if err := json.Unmarshal(run.Outputs, &outputs); err != nil {
		t.Fatalf("outputs %s: %v", run.Outputs, err)
	}
	want := map[string]any{
		"hello.greeting": "https://files/outputs/files/greeting.txt",
		"hello.dir":      "s3://run-a/v1/workflow-runs/a/outputs/files/dir/",
		"hello.n":        float64(3),
		"hello.list":     []any{"https://files/outputs/files/x.txt", "plain"},
		"hello.nested":   map[string]any{"f": "https://files/outputs/files/y.txt", "b": true, "z": nil},
	}
	got, _ := json.Marshal(outputs)
	exp, _ := json.Marshal(want)
	if string(got) != string(exp) {
		t.Errorf("outputs = %s, want %s", got, exp)
	}

	// nothing stored the task's output: no URL to a missing object
	var tasks TaskListResponse
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks", &tasks)
	if len(tasks.TaskLogs) != 1 || tasks.TaskLogs[0].Stdout != "" || tasks.TaskLogs[0].Stderr != "" {
		t.Errorf("task logs = %+v, want no stdout or stderr", tasks.TaskLogs)
	}
	var task TaskLog
	getJSON(t, r, "/ga4gh/wes/v1/runs/a/tasks/t1", &task)
	if task.Stdout != "" || task.Stderr != "" {
		t.Errorf("task log = %+v, want no stdout or stderr", task)
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ga4gh/wes/v1/runs/a/files/logs/run.log", nil))
	if rec.Code != http.StatusFound || len(files.served) != 1 {
		t.Errorf("files route: %d, served %q; want the files handler", rec.Code, files.served)
	}
}

// Without run files, responses keep s3:// URIs and there is no files route.
func TestWithoutRunFilesURIsStayS3(t *testing.T) {
	r := newFilesRouter(t, nil)
	var run RunLog
	getJSON(t, r, "/ga4gh/wes/v1/runs/a", &run)
	if run.RunLog == nil || run.RunLog.Stdout != "s3://run-a/v1/workflow-runs/a/logs/run.log" {
		t.Errorf("run log = %+v, want the s3:// URI", run.RunLog)
	}
	if !strings.Contains(string(run.Outputs), "s3://run-a/v1/workflow-runs/a/outputs/files/greeting.txt") {
		t.Errorf("outputs = %s, want s3:// URIs", run.Outputs)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ga4gh/wes/v1/runs/a/files/logs/run.log", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("files route without run files: %d, want 404", rec.Code)
	}
}

// Rewriting outputs keeps every other value exactly: large integers keep
// their digits, and outputs without a file URI come back byte for byte.
func TestOutputURLsKeepOtherValues(t *testing.T) {
	h := NewHandler(nil)
	h.SetFiles(&fakeFiles{})
	run := &domain.Run{RunID: "a"}
	layout := storage.Layout{Bucket: "run-a"}
	plain := json.RawMessage(`{"z":1,"n":12345678901234567890,"s":"<b>"}`)
	if got := h.outputURLs(run, layout, plain); string(got) != string(plain) {
		t.Errorf("unchanged outputs = %s, want %s", got, plain)
	}
	in := json.RawMessage(`{"n":9007199254740993,"f":"s3://run-a/` + layout.RunRoot("a") + `outputs/files/x.txt"}`)
	got := string(h.outputURLs(run, layout, in))
	if !strings.Contains(got, `"n":9007199254740993`) || !strings.Contains(got, `"https://files/outputs/files/x.txt"`) {
		t.Errorf("outputs = %s, want n kept and f rewritten", got)
	}
}
