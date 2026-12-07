package tasklogs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/runbucket"
	"github.com/anuragxxd/conquest/internal/storage"
)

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

// objects stores puts in memory; putErr fails puts from the failAfter-th
// on.
type objects struct {
	put       map[string]string
	putErr    error
	failAfter int
	clientErr error
}

func (o *objects) Client(context.Context, string) (string, runbucket.Client, error) {
	if o.clientErr != nil {
		return "", nil, o.clientErr
	}
	return "run-bucket", o, nil
}

func (o *objects) Presign(context.Context, string, string, string, time.Duration) (*url.URL, error) {
	return nil, errors.New("no")
}

func (o *objects) Put(_ context.Context, bucket, key string, r io.Reader, size int64) error {
	if o.putErr != nil && len(o.put) >= o.failAfter {
		return o.putErr
	}
	data, _ := io.ReadAll(r)
	if int64(len(data)) != size {
		return errors.New("size mismatch")
	}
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

func setup(r runs) (*Store, *objects) {
	objs := &objects{put: map[string]string{}}
	return New(Config{}, r, objs, slog.New(slog.NewTextHandler(io.Discard, nil))), objs
}

func endedTask() *domain.Task {
	return &domain.Task{TaskID: "task-1", RunID: "run-1", BackendName: "protes", BackendRef: "JT1", Attempt: 2, State: domain.StateComplete}
}

func endedStatus(logs ...backend.ExecutorLog) *backend.BackendStatus {
	return &backend.BackendStatus{Phase: domain.StateComplete, Details: map[string]any{"endpoint": "protes"}, ExecutorLogs: logs}
}

// keep returns the task with the details the reconciler would store.
func keep(t *testing.T, task *domain.Task, st *backend.BackendStatus) *domain.Task {
	t.Helper()
	bs, err := json.Marshal(st.Details)
	if err != nil {
		t.Fatal(err)
	}
	task.BackendState = bs
	return task
}

// Each executor's non-empty streams are stored under the run's logs; the
// task names the last executor's keys.
func TestTaskEndedStoresExecutorOutput(t *testing.T) {
	s, objs := setup(runs{})
	task, st := endedTask(), endedStatus(
		backend.ExecutorLog{Stdout: "first\n"},
		backend.ExecutorLog{Stdout: "second\n", Stderr: "warning\n"},
	)

	s.TaskEnded(context.Background(), task, st)

	root := "run-bucket/v1/workflow-runs/run-1/"
	want := map[string]string{
		root + "logs/tasks/task-1/attempt-002/executor-0.stdout.log": "first\n",
		root + "logs/tasks/task-1/attempt-002/executor-1.stdout.log": "second\n",
		root + "logs/tasks/task-1/attempt-002/executor-1.stderr.log": "warning\n",
	}
	if len(objs.put) != len(want) {
		t.Fatalf("stored %v, want %v", objs.put, want)
	}
	for k, v := range want {
		if objs.put[k] != v {
			t.Errorf("%s = %q, want %q", k, objs.put[k], v)
		}
	}
	if _, ok := st.Details[DetailError]; ok {
		t.Errorf("details %v: want no error", st.Details)
	}

	stdout, stderr, logs := s.TaskLogs(keep(t, task, st))
	if stdout != "logs/tasks/task-1/attempt-002/executor-1.stdout.log" ||
		stderr != "logs/tasks/task-1/attempt-002/executor-1.stderr.log" || logs != nil {
		t.Errorf("TaskLogs = %q, %q, %q", stdout, stderr, logs)
	}
}

// A stream the executor didn't report is neither stored nor named.
func TestTaskEndedNamesOnlyStoredStreams(t *testing.T) {
	s, objs := setup(runs{})
	task, st := endedTask(), endedStatus(backend.ExecutorLog{Stdout: "only stdout"})

	s.TaskEnded(context.Background(), task, st)

	if len(objs.put) != 1 {
		t.Fatalf("stored %v", objs.put)
	}
	stdout, stderr, _ := s.TaskLogs(keep(t, task, st))
	if stdout == "" || stderr != "" {
		t.Errorf("TaskLogs = %q, %q; want stdout only", stdout, stderr)
	}
}

// Without output, off, or for a task that is not stored with a run,
// nothing is stored and nothing noted.
func TestTaskEndedWithoutOutputStoresNothing(t *testing.T) {
	s, objs := setup(runs{})
	st := endedStatus()
	s.TaskEnded(context.Background(), endedTask(), st)
	if len(objs.put) != 0 || len(st.Details) != 1 {
		t.Errorf("no output: stored %v, details %v", objs.put, st.Details)
	}

	off := New(Config{Off: true}, runs{}, objs, nil)
	st = endedStatus(backend.ExecutorLog{Stdout: "x"})
	off.TaskEnded(context.Background(), endedTask(), st)
	if !off.Off() || len(objs.put) != 0 || len(st.Details) != 1 {
		t.Errorf("off: stored %v, details %v", objs.put, st.Details)
	}

	if !New(Config{}, runs{}, nil, nil).Off() {
		t.Error("without objects: want off")
	}
}

// Failures leave the run as it is and give the owner a reason only.
func TestTaskEndedFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		runs    runs
		objects func(*objects)
		reason  string
	}{
		"run lookup fails": {runs: runs{err: errors.New("db down at 10.0.0.1")}, reason: "run storage unavailable"},
		"run missing":      {runs: runs{missing: true}, reason: "run not found"},
		"run data deleted": {runs: runs{deleted: true}, reason: "run data deleted"},
		"no client":        {objects: func(o *objects) { o.clientErr = errors.New("secret x") }, reason: "run storage unavailable"},
		"put fails":        {objects: func(o *objects) { o.putErr = errors.New("s3 at 10.0.0.2") }, reason: "run storage unavailable"},
	} {
		s, objs := setup(tc.runs)
		if tc.objects != nil {
			tc.objects(objs)
		}
		task, st := endedTask(), endedStatus(backend.ExecutorLog{Stdout: "out"})

		s.TaskEnded(context.Background(), task, st)

		if st.Details[DetailError] != tc.reason || len(objs.put) != 0 {
			t.Errorf("%s: details %v, stored %v; want reason %q", name, st.Details, objs.put, tc.reason)
		}
		stdout, stderr, logs := s.TaskLogs(keep(t, task, st))
		if stdout != "" || stderr != "" || strings.Join(logs, "|") != "executor logs not stored: "+tc.reason {
			t.Errorf("%s: TaskLogs = %q, %q, %q", name, stdout, stderr, logs)
		}
	}
}

// A store that fails part way names what was stored, and the reason.
func TestTaskEndedPartialFailureKeepsStoredKeys(t *testing.T) {
	s, objs := setup(runs{})
	objs.putErr, objs.failAfter = errors.New("quota"), 1
	task, st := endedTask(), endedStatus(backend.ExecutorLog{Stdout: "out", Stderr: "err"})

	s.TaskEnded(context.Background(), task, st)

	stdout, stderr, logs := s.TaskLogs(keep(t, task, st))
	if stdout != "logs/tasks/task-1/attempt-002/executor-0.stdout.log" || stderr != "" ||
		strings.Join(logs, "|") != "executor logs not stored: run storage unavailable" {
		t.Errorf("TaskLogs = %q, %q, %q", stdout, stderr, logs)
	}
}

// Stored details that don't name keys under the task logs are ignored.
func TestTaskLogsIgnoresForeignKeys(t *testing.T) {
	s, _ := setup(runs{})
	for _, state := range []string{
		``,
		`not json`,
		`{"executor_logs":[{"stdout":"outputs/secret","stderr":"logs/tasks/../../x"}]}`,
		`{"executor_logs":"x"}`,
		`{"executor_logs":[]}`,
	} {
		task := endedTask()
		task.BackendState = []byte(state)
		if stdout, stderr, logs := s.TaskLogs(task); stdout != "" || stderr != "" || logs != nil {
			t.Errorf("%q: TaskLogs = %q, %q, %q", state, stdout, stderr, logs)
		}
	}
}

// A backend that couldn't read the output says why, and so does the task.
func TestTaskEndedNotesWhyTheBackendGaveNoOutput(t *testing.T) {
	s, objs := setup(runs{})
	task, st := endedTask(), endedStatus()
	st.ExecutorLogsError = "executors' output too large to read"

	s.TaskEnded(context.Background(), task, st)

	_, _, logs := s.TaskLogs(keep(t, task, st))
	if len(objs.put) != 0 || strings.Join(logs, "|") != "executor logs not stored: executors' output too large to read" {
		t.Errorf("stored %v, system logs %q", objs.put, logs)
	}
}
