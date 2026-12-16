package provenance

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/runbucket"
	"github.com/anuragxxd/conquest/internal/storage"
)

// endpoint answers provenance requests with the next of its answers.
type endpoint struct {
	answers []answer
	asked   []string
	// usage answers usage requests; zero: 404
	usage      answer
	askedUsage []string
}

type answer struct {
	body   string
	status int
	err    error
}

func (e *endpoint) Provenance(_ context.Context, id string) ([]byte, int, error) {
	e.asked = append(e.asked, id)
	a := e.answers[0]
	if len(e.answers) > 1 {
		e.answers = e.answers[1:]
	}
	return []byte(a.body), a.status, a.err
}

func (e *endpoint) Usage(_ context.Context, id string) ([]byte, int, error) {
	e.askedUsage = append(e.askedUsage, id)
	if e.usage == (answer{}) {
		return nil, http.StatusNotFound, nil
	}
	return []byte(e.usage.body), e.usage.status, e.usage.err
}

func (e *endpoint) TaskURL(id string) string {
	return "https://gw.example.org/ga4gh/tes/v1/tasks/" + id
}

type runs struct {
	err     error
	deleted bool
	missing bool
}

func (r runs) Run(_ context.Context, id string) (*domain.Run, error) {
	if r.err != nil {
		return nil, r.err
	}
	if r.missing {
		return nil, nil
	}
	run := &domain.Run{RunID: id}
	if r.deleted {
		now := time.Now()
		run.DataDeletedAt = &now
	}
	return run, nil
}

func (runs) LayoutOf(*domain.Run) storage.Layout {
	return storage.Layout{Bucket: "run-bucket", Version: "v1"}
}

// objects stores puts in memory.
type objects struct {
	put    map[string]string
	putErr error
}

func (o *objects) Client(context.Context, string) (string, runbucket.Client, error) {
	return "run-bucket", o, nil
}

func (o *objects) Presign(context.Context, string, string, string, time.Duration) (*url.URL, error) {
	return nil, errors.New("no")
}

func (o *objects) Put(_ context.Context, bucket, key string, r io.Reader, _ int64) error {
	if o.putErr != nil {
		return o.putErr
	}
	data, _ := io.ReadAll(r)
	o.put[bucket+"/"+key] = string(data)
	return nil
}

func (o *objects) Get(context.Context, string, string) (io.ReadCloser, error) {
	return nil, errors.New("no")
}
func (o *objects) Delete(context.Context, string, string) error         { return nil }
func (o *objects) Exists(context.Context, string, string) (bool, error) { return false, nil }
func (o *objects) ListPrefix(context.Context, string, string) ([]string, error) {
	return nil, nil
}

const record = `{"task_id":"JT1","pipeline":[{"plugin":"random"}],"attempts":[{"backend":"tesk-fi","outcome":"COMPLETE"}]}`

func setup(t *testing.T, ep *endpoint) (*Attacher, *objects) {
	t.Helper()
	objs := &objects{put: map[string]string{}}
	a := New(Config{}, func(name string) (Endpoint, bool) {
		if name == "protes" {
			return ep, true
		}
		return nil, false
	}, runs{}, objs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.retryDelay = 0
	return a, objs
}

func remoteTask() *domain.Task {
	return &domain.Task{TaskID: "task-1", RunID: "run-1", BackendName: "protes", BackendRef: "JT1", Attempt: 2, State: domain.StateComplete}
}

func ended(t *testing.T, a *Attacher, task *domain.Task) *backend.BackendStatus {
	t.Helper()
	st := &backend.BackendStatus{Phase: task.State, Details: map[string]any{"endpoint": task.BackendName}}
	a.TaskEnded(context.Background(), task, st)
	return st
}

func TestKey(t *testing.T) {
	for task, want := range map[*domain.Task]string{
		{TaskID: "abc-1", Attempt: 0}:    "outputs/provenance/abc-1/attempt-000.json",
		{TaskID: "abc-1", Attempt: 12}:   "outputs/provenance/abc-1/attempt-012.json",
		{TaskID: "../x/y z", Attempt: 1}: "outputs/provenance/.._x_y_z/attempt-001.json",
		{TaskID: "..", Attempt: 0}:       "outputs/provenance/_/attempt-000.json",
	} {
		if got := provenanceRecord.key(task); got != want {
			t.Errorf("key(%q) = %q, want %q", task.TaskID, got, want)
		}
	}
}

func TestAttachStoresTheRecordUnderTheRunsOutputs(t *testing.T) {
	ep := &endpoint{answers: []answer{{body: record, status: http.StatusOK}}}
	a, objs := setup(t, ep)
	st := ended(t, a, remoteTask())

	key := "run-bucket/v1/workflow-runs/run-1/outputs/provenance/task-1/attempt-002.json"
	if objs.put[key] != record {
		t.Fatalf("stored %v, want the record at %s", objs.put, key)
	}
	if st.Details[DetailKey] != "outputs/provenance/task-1/attempt-002.json" || st.Details[DetailError] != nil {
		t.Errorf("details %v", st.Details)
	}
	if strings.Join(ep.asked, ",") != "JT1" || st.Details["endpoint"] != "protes" {
		t.Errorf("asked %v, details %v", ep.asked, st.Details)
	}
}

func TestAttachRecordsWhyNothingWasAttached(t *testing.T) {
	for name, tc := range map[string]struct {
		answers []answer
		putErr  error
		runErr  error
		missing bool
		want    string
		asked   int
	}{
		"no provenance":      {answers: []answer{{status: http.StatusNotFound}}, want: "endpoint has no provenance for the task (HTTP 404)", asked: 1},
		"not implemented":    {answers: []answer{{status: http.StatusNotImplemented}}, want: "endpoint has no provenance for the task (HTTP 501)", asked: 1},
		"forbidden":          {answers: []answer{{status: http.StatusForbidden, body: "no"}}, want: "endpoint refused the provenance request (HTTP 403)", asked: 1},
		"too large":          {answers: []answer{{status: http.StatusOK, body: "[" + strings.Repeat(" ", MaxRecord) + "]"}}, want: "endpoint's provenance is too large", asked: 1},
		"not JSON":           {answers: []answer{{status: http.StatusOK, body: "<html>"}}, want: "endpoint's provenance is not JSON", asked: 1},
		"server error twice": {answers: []answer{{status: http.StatusBadGateway}}, want: "endpoint failed to give the provenance (HTTP 502)", asked: 2},
		"unreachable twice":  {answers: []answer{{err: errors.New("dial tcp: refused")}}, want: "endpoint unreachable", asked: 2},
		"storage fails":      {answers: []answer{{status: http.StatusOK, body: record}}, putErr: errors.New("S3 down"), want: "run storage unavailable", asked: 1},
		"run unreadable":     {answers: []answer{{status: http.StatusOK, body: record}}, runErr: errors.New("db down"), want: "run storage unavailable", asked: 0},
		"run not found":      {answers: []answer{{status: http.StatusOK, body: record}}, missing: true, want: "run not found", asked: 0},
	} {
		ep := &endpoint{answers: tc.answers}
		a, objs := setup(t, ep)
		objs.putErr = tc.putErr
		a.runs = runs{err: tc.runErr, missing: tc.missing}
		st := ended(t, a, remoteTask())
		if st.Details[DetailError] != tc.want || st.Details[DetailKey] != nil {
			t.Errorf("%s: details %v, want error %q", name, st.Details, tc.want)
		}
		if len(ep.asked) != tc.asked {
			t.Errorf("%s: asked %d times, want %d", name, len(ep.asked), tc.asked)
		}
	}
}

// A run whose data retention deleted gets nothing written back.
func TestAttachSkipsDeletedRunData(t *testing.T) {
	ep := &endpoint{answers: []answer{{status: http.StatusOK, body: record}}}
	a, objs := setup(t, ep)
	a.runs = runs{deleted: true}
	st := ended(t, a, remoteTask())
	if len(objs.put) != 0 || len(ep.asked) != 0 || st.Details[DetailError] != "run data deleted" {
		t.Errorf("stored %v, asked %v, details %v", objs.put, ep.asked, st.Details)
	}
}

// Owners read reasons, never causes (addresses, auth errors).
func TestReasonsHideCauses(t *testing.T) {
	if got := reason(&failure{reason: "endpoint unreachable", cause: errors.New("dial tcp 10.0.0.1:443")}); got != "endpoint unreachable" {
		t.Errorf("reason %q", got)
	}
	if got := reason(errors.New("dial tcp 10.0.0.1:443")); got != "internal error" {
		t.Errorf("reason of a bare error %q", got)
	}
	if got := (&failure{reason: "r", cause: errors.New("c")}).Error(); got != "r: c" {
		t.Errorf("Error %q", got)
	}
}

func TestAttachRetriesOnce(t *testing.T) {
	ep := &endpoint{answers: []answer{{status: http.StatusServiceUnavailable}, {status: http.StatusOK, body: record}}}
	a, objs := setup(t, ep)
	st := ended(t, a, remoteTask())
	if len(ep.asked) != 2 || len(objs.put) != 1 || st.Details[DetailKey] == nil {
		t.Errorf("asked %v, stored %v, details %v", ep.asked, objs.put, st.Details)
	}
}

func TestAttachSkipsLocalUnsubmittedAndUnknownTasks(t *testing.T) {
	ep := &endpoint{answers: []answer{{status: http.StatusOK, body: record}}}
	a, objs := setup(t, ep)
	local := remoteTask()
	local.BackendName = ""
	unsubmitted := remoteTask()
	unsubmitted.BackendRef = ""
	unknown := remoteTask()
	unknown.BackendName = "gone"
	for _, task := range []*domain.Task{local, unsubmitted} {
		if st := ended(t, a, task); st.Details[DetailKey] != nil || st.Details[DetailError] != nil {
			t.Errorf("%+v: details %v", task, st.Details)
		}
	}
	if st := ended(t, a, unknown); st.Details[DetailError] != "endpoint gone is not configured" {
		t.Errorf("unknown endpoint: details %v", st.Details)
	}
	if len(ep.asked) != 0 || len(objs.put) != 0 {
		t.Errorf("asked %v, stored %v", ep.asked, objs.put)
	}
}

func TestAttachOffDoesNothing(t *testing.T) {
	ep := &endpoint{answers: []answer{{status: http.StatusOK, body: record}}}
	a, objs := setup(t, ep)
	a.cfg.Off, a.cfg.UsageOff = true, true
	st := &backend.BackendStatus{Phase: domain.StateComplete}
	a.TaskEnded(context.Background(), remoteTask(), st)
	if len(ep.asked)+len(ep.askedUsage) != 0 || len(objs.put) != 0 || st.Details != nil {
		t.Errorf("asked %v, stored %v, details %v", ep.asked, objs.put, st.Details)
	}
	if a := New(Config{}, nil, runs{}, nil, nil); !a.Off() || !a.UsageOff() {
		t.Error("without run storage: want off")
	}
}

func TestAttachMakesDetailsWhenThereAreNone(t *testing.T) {
	ep := &endpoint{answers: []answer{{status: http.StatusOK, body: record}}}
	a, _ := setup(t, ep)
	st := &backend.BackendStatus{Phase: domain.StateComplete}
	a.TaskEnded(context.Background(), remoteTask(), st)
	if st.Details[DetailKey] == nil {
		t.Errorf("details %v", st.Details)
	}
}

func state(t *testing.T, details map[string]any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(details)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDescribeTask(t *testing.T) {
	ep := &endpoint{}
	a, _ := setup(t, ep)

	attached := remoteTask()
	attached.BackendState = state(t, map[string]any{"endpoint": "protes", DetailKey: "outputs/provenance/task-1/attempt-002.json"})
	uri, logs, key, _ := a.DescribeTask(attached)
	if uri != "https://gw.example.org/ga4gh/tes/v1/tasks/JT1" || key != "outputs/provenance/task-1/attempt-002.json" ||
		strings.Join(logs, "|") != "state: COMPLETE|endpoint: protes|remote task: JT1" {
		t.Errorf("attached: %q %q %q", uri, logs, key)
	}

	failed := remoteTask()
	failed.State = domain.StateSystemError
	failed.BackendState = state(t, map[string]any{DetailError: "endpoint unreachable"})
	uri, logs, key, _ = a.DescribeTask(failed)
	if uri == "" || key != "" ||
		strings.Join(logs, "|") != "state: SYSTEM_ERROR|endpoint: protes|remote task: JT1|provenance not attached: endpoint unreachable" {
		t.Errorf("failed: %q %q %q", uri, logs, key)
	}

	running := remoteTask()
	running.State = domain.StateRunning
	if _, logs, _, _ := a.DescribeTask(running); strings.Join(logs, "|") != "state: RUNNING|endpoint: protes|remote task: JT1" {
		t.Errorf("running: %q", logs)
	}

	local := &domain.Task{TaskID: "t", BackendRef: "job-t", State: domain.StateComplete, BackendState: json.RawMessage(`{"pod_name":"p"}`)}
	uri, logs, key, _ = a.DescribeTask(local)
	if uri != "" || key != "" || strings.Join(logs, "|") != "state: COMPLETE|endpoint: local" {
		t.Errorf("local: %q %q %q", uri, logs, key)
	}

	gone := remoteTask()
	gone.BackendName = "gone"
	gone.BackendState = json.RawMessage(`not json`)
	if uri, logs, key, _ := a.DescribeTask(gone); uri != "" || key != "" || strings.Join(logs, "|") != "state: COMPLETE|endpoint: gone|remote task: JT1" {
		t.Errorf("unknown endpoint: %q %q %q", uri, logs, key)
	}

	// a stored key outside the provenance prefix is never handed out
	forged := remoteTask()
	forged.BackendState = state(t, map[string]any{DetailKey: "work/secret"})
	if _, _, key, _ := a.DescribeTask(forged); key != "" {
		t.Errorf("forged key %q handed out", key)
	}
}
