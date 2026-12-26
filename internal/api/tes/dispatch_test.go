package tes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/repository"
	"github.com/anuragxxd/conquest/internal/repository/pg"
)

type memTasks struct {
	repository.TaskStore // unused methods panic
	tasks                map[string]*domain.Task
}

func (m *memTasks) Create(_ context.Context, t *domain.Task) error {
	m.tasks[t.TaskID] = t
	return nil
}

func (m *memTasks) Get(_ context.Context, id string) (*domain.Task, error) {
	if t, ok := m.tasks[id]; ok {
		return t, nil
	}
	return nil, pg.ErrNotFound
}

func (m *memTasks) UpdateState(_ context.Context, id string, from, to domain.State) error {
	if m.tasks[id].State != from {
		return errors.New("concurrent update")
	}
	m.tasks[id].State = to
	return nil
}

type memEvents struct{ repository.EventStore }

func (memEvents) Append(context.Context, *domain.Event) error { return nil }

type countingBackend struct{ submits, cancels int }

func (b *countingBackend) Submit(context.Context, *domain.Task) error { b.submits++; return nil }
func (b *countingBackend) Cancel(context.Context, *domain.Task) error { b.cancels++; return nil }
func (b *countingBackend) Refresh(context.Context, *domain.Task) (*backend.BackendStatus, error) {
	return nil, nil
}

type notifier struct{ n int }

func (n *notifier) Notify() { n.n++ }

func TestAsyncCreateStoresTheTaskQueuedAndNotifies(t *testing.T) {
	tasks, be, disp := &memTasks{tasks: map[string]*domain.Task{}}, &countingBackend{}, &notifier{}
	h := NewHandler(nil, tasks, memEvents{}, be)
	h.SetDispatcher(disp)
	req := &Task{Executors: []Executor{{Image: "ubuntu:24.04", Command: []string{"true"}}}}
	w := httptest.NewRecorder()

	h.createAndSubmitTask(w, httptest.NewRequest(http.MethodPost, "/ga4gh/tes/v1/tasks", nil), req, "run-1", nil)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	var resp CreateTaskResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	task := tasks.tasks[resp.ID]
	if task == nil || task.State != domain.StateQueued || task.BackendRef != "" {
		t.Fatalf("task = %+v, want QUEUED and undispatched", task)
	}
	if be.submits != 0 || disp.n != 1 {
		t.Fatalf("submits = %d, notifications = %d; want 0 and 1", be.submits, disp.n)
	}
}

func TestCancellingAnUndispatchedTaskSkipsTheBackend(t *testing.T) {
	task := domain.NewTask("run-1")
	task.TESTaskID = task.TaskID
	tasks, be := &memTasks{tasks: map[string]*domain.Task{task.TaskID: task}}, &countingBackend{}
	h := NewHandler(nil, tasks, memEvents{}, be)
	h.SetDispatcher(&notifier{})
	r := chi.NewRouter()
	h.Routes(r)
	w := httptest.NewRecorder()

	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/ga4gh/tes/v1/tasks/"+task.TaskID+":cancel", strings.NewReader("{}")))

	if w.Code != http.StatusOK || task.State != domain.StateCanceled {
		t.Fatalf("status = %d, state = %s: %s", w.Code, task.State, w.Body)
	}
	if be.cancels != 0 {
		t.Fatalf("backend Cancel called %d times for a task no backend has", be.cancels)
	}
}

// attemptTasks records capability attempts as the task store does.
type attemptTasks struct {
	memTasks
	current          int64
	log              []string
	assignErr        error
	failInitializing bool
}

func (m *attemptTasks) RevokeCapabilityAttempt(_ context.Context, _ string, attempt int64) error {
	m.log = append(m.log, "revoke")
	if m.current == attempt {
		m.current++
	}
	return nil
}

func (m *attemptTasks) BeginCapabilityAttempt(context.Context, string) (int64, error) {
	m.current++
	return m.current, nil
}

func (m *attemptTasks) AssignBackendForAttempt(_ context.Context, id, name, ref string, route json.RawMessage, attempt int64) (bool, error) {
	m.log = append(m.log, "assign")
	if m.assignErr != nil {
		return false, m.assignErr
	}
	if m.current != attempt || m.tasks[id].BackendRef != "" && m.tasks[id].BackendRef != ref {
		return false, nil
	}
	m.tasks[id].BackendName, m.tasks[id].BackendRef, m.tasks[id].Route = name, ref, route
	return true, nil
}

// attemptBackend begins an attempt for each submission, as routing does.
type attemptBackend struct {
	countingBackend
	store *attemptTasks
	stale bool // another attempt begins during the submission
}

func (b *attemptBackend) Submit(ctx context.Context, task *domain.Task) error {
	b.submits++
	task.CapAttempt, _ = b.store.BeginCapabilityAttempt(ctx, task.TaskID)
	if b.stale {
		_, _ = b.store.BeginCapabilityAttempt(ctx, task.TaskID)
	}
	task.BackendRef = "ref-1"
	return nil
}

func syncCreate(t *testing.T, tasks *attemptTasks, be *attemptBackend) *httptest.ResponseRecorder {
	t.Helper()
	h := NewHandler(nil, tasks, memEvents{}, be)
	req := &Task{Executors: []Executor{{Image: "ubuntu:24.04", Command: []string{"true"}}}}
	w := httptest.NewRecorder()
	h.createAndSubmitTask(w, httptest.NewRequest(http.MethodPost, "/ga4gh/tes/v1/tasks", nil), req, "run-1", nil)
	return w
}

// Without a dispatcher, the backend is recorded for the submission's
// attempt only; a stale submission is canceled.
func TestSyncCreateAssignsForTheAttempt(t *testing.T) {
	tasks := &attemptTasks{memTasks: memTasks{tasks: map[string]*domain.Task{}}}
	be := &attemptBackend{store: tasks}
	if w := syncCreate(t, tasks, be); w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	if strings.Join(tasks.log, ",") != "assign" || be.cancels != 0 {
		t.Errorf("calls = %v, cancels = %d", tasks.log, be.cancels)
	}

	tasks = &attemptTasks{memTasks: memTasks{tasks: map[string]*domain.Task{}}}
	be = &attemptBackend{store: tasks, stale: true}
	if w := syncCreate(t, tasks, be); w.Code == http.StatusOK {
		t.Fatalf("stale submission answered 200")
	}
	if be.cancels != 1 {
		t.Errorf("stale submission not canceled")
	}
	if strings.Join(tasks.log, ",") != "assign,revoke" {
		t.Errorf("calls = %v, want the stale attempt revoked", tasks.log)
	}
}

// A submission canceled because INITIALIZING couldn't be written has its
// attempt revoked too.
func TestSyncCreateRevokesWhenInitializingFails(t *testing.T) {
	tasks := &attemptTasks{memTasks: memTasks{tasks: map[string]*domain.Task{}}, failInitializing: true}
	be := &attemptBackend{store: tasks}
	if w := syncCreate(t, tasks, be); w.Code == http.StatusOK {
		t.Fatalf("answered 200")
	}
	if strings.Join(tasks.log, ",") != "assign,revoke" || be.cancels != 1 {
		t.Errorf("calls = %v, cancels = %d", tasks.log, be.cancels)
	}
}

func (m *attemptTasks) UpdateState(ctx context.Context, id string, from, to domain.State) error {
	if m.failInitializing && to == domain.StateInitializing {
		return errors.New("connection reset")
	}
	return m.memTasks.UpdateState(ctx, id, from, to)
}

// A submission whose backend can't be recorded is canceled and its attempt
// revoked.
func TestSyncCreateRevokesAnUnrecordedAttempt(t *testing.T) {
	tasks := &attemptTasks{memTasks: memTasks{tasks: map[string]*domain.Task{}}, assignErr: errors.New("connection reset")}
	be := &attemptBackend{store: tasks}
	if w := syncCreate(t, tasks, be); w.Code == http.StatusOK {
		t.Fatalf("answered 200")
	}
	if strings.Join(tasks.log, ",") != "assign,revoke" || be.cancels != 1 {
		t.Errorf("calls = %v, cancels = %d", tasks.log, be.cancels)
	}
}
