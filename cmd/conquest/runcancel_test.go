package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/config"
	"github.com/anuragxxd/conquest/internal/controller"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/repository"
	"github.com/anuragxxd/conquest/internal/storage"
)

// cancelRuns is a run store with what canceling and the gateway need.
type cancelRuns struct {
	repository.RunStore
	states map[string]domain.State
}

func (s cancelRuns) Get(_ context.Context, id string) (*domain.Run, error) {
	return &domain.Run{RunID: id, State: s.states[id]}, nil
}

func (s cancelRuns) GetStatus(_ context.Context, id string) (domain.State, error) {
	return s.states[id], nil
}

func (s cancelRuns) UpdateState(_ context.Context, id string, _, to domain.State) error {
	s.states[id] = to
	return nil
}

// cancelTasks is a task store with one task per run.
type cancelTasks struct {
	repository.TaskStore
	taskByID
}

func (s cancelTasks) Get(ctx context.Context, id string) (*domain.Task, error) {
	return s.taskByID.Get(ctx, id)
}

func (s cancelTasks) ListByRunID(_ context.Context, runID string, _ repository.Page) (*repository.PageResult[*domain.Task], error) {
	return &repository.PageResult[*domain.Task]{Items: []*domain.Task{s.taskByID["task-"+runID]}}, nil
}

type noEvents struct{ repository.EventStore }

func (noEvents) Append(context.Context, *domain.Event) error { return nil }

// failingCancel is a backend that can't cancel tasks.
type failingCancel struct {
	backend.TaskBackend
	called chan string
}

func (b failingCancel) Cancel(_ context.Context, task *domain.Task) error {
	b.called <- task.TaskID
	return errors.New("endpoint unreachable")
}

// Canceling a run closes its tasks' storage access although their backend
// refuses to cancel them and they stay RUNNING; other runs keep theirs.
func TestStorageGateway_RunCancelRevokesWhenBackendCancelFails(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", testCreds.AccessKeyID)
	t.Setenv("AWS_SECRET_ACCESS_KEY", testCreds.SecretAccessKey)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	layout := storage.Layout{Bucket: "conquest", Version: "v1"}
	runs := cancelRuns{states: map[string]domain.State{"a": domain.StateRunning, "b": domain.StateRunning}}
	tasks := cancelTasks{taskByID: taskByID{}}
	for runID := range runs.states {
		tasks.taskByID["task-"+runID] = &domain.Task{TaskID: "task-" + runID, RunID: runID, State: domain.StateRunning, CreatedAt: time.Now(),
			TaskRequestPayload: []byte(`{"inputs": [{"url": "s3://conquest/v1/workflow-runs/` + runID + `/in.txt", "path": "/work/in.txt"}]}`)}
	}
	gw, _, err := newStorageGateway(&config.Config{
		S3Bucket:             "conquest",
		S3Endpoint:           "http://s3.internal:8333",
		S3Region:             "us-east-1",
		StorageIsolation:     true,
		StorageGatewaySecret: strings.Repeat("s", 32),
		InternalBaseURL:      "http://conquest.internal:8080",
	}, layout, tasks, runs, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	gw.Routes(router)
	status := func(runID string) int {
		root, query, _ := strings.Cut(gw.TaskRoot("", "task-"+runID), "?")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, root+"/conquest/v1/workflow-runs/"+runID+"/in.txt?"+query, nil))
		return rec.Code
	}
	for _, runID := range []string{"a", "b"} {
		if got := status(runID); got != http.StatusTemporaryRedirect {
			t.Fatalf("run %s before the cancel: status = %d, want 307", runID, got)
		}
	}

	canceled := failingCancel{called: make(chan string, 1)}
	ctrl := controller.NewRunController(runs, tasks, noEvents{}, layout, nil, log)
	ctrl.SetTaskBackend(canceled)
	if err := ctrl.CancelRun(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if got := status("a"); got != http.StatusGone {
		t.Errorf("canceled run: status = %d, want 410", got)
	}
	select {
	case <-canceled.called:
	case <-time.After(5 * time.Second):
		t.Fatal("the backend was not asked to cancel the task")
	}
	if state := tasks.taskByID["task-a"].State; state != domain.StateRunning {
		t.Fatalf("task state = %s, want RUNNING: the backend's cancel failed", state)
	}
	if got := status("a"); got != http.StatusGone {
		t.Errorf("after the failed backend cancel: status = %d, want 410", got)
	}
	if got := status("b"); got != http.StatusTemporaryRedirect {
		t.Errorf("run that wasn't canceled: status = %d, want 307", got)
	}
}
