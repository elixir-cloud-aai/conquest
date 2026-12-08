package reconciler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/domain"
)

// A task that ends other than COMPLETE keeps the backend's failure reason,
// even without other details; one that completes or still runs doesn't.
func TestReconcileTask_KeepsTheFailureReason(t *testing.T) {
	for phase, want := range map[domain.State]string{
		domain.StateSystemError:   "endpoint tes-a unreachable for 10m0s",
		domain.StateExecutorError: "endpoint tes-a unreachable for 10m0s",
		domain.StateComplete:      "",
		domain.StateRunning:       "",
	} {
		store := &stubTaskStore{}
		be := &stubBackend{status: &backend.BackendStatus{Phase: phase, Reason: "remote endpoint unreachable: dial 10.0.0.1",
			FailureReason: "endpoint tes-a unreachable for 10m0s"}}
		r := New(store, &stubEventStore{}, be, DefaultConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		task := domain.NewTask("run-1")
		task.TESTaskID = task.TaskID
		task.State = domain.StateRunning
		if phase == domain.StateRunning {
			task.State = domain.StateInitializing
		}

		r.reconcileTask(context.Background(), task)

		var state map[string]any
		if len(store.backendState) > 0 {
			if err := json.Unmarshal(store.backendState, &state); err != nil {
				t.Fatalf("%s: backend state %s: %v", phase, store.backendState, err)
			}
		}
		if got, _ := state[backend.DetailFailureReason].(string); got != want {
			t.Errorf("%s: failure reason %q, want %q", phase, got, want)
		}
	}
}

// A failure without details of its own (e.g. a removed endpoint) keeps
// the details stored before.
func TestReconcileTask_FailureWithoutDetailsKeepsStoredDetails(t *testing.T) {
	store := &stubTaskStore{}
	be := &stubBackend{status: &backend.BackendStatus{Phase: domain.StateSystemError,
		Reason: `endpoint "gone" is no longer configured`, FailureReason: `endpoint "gone" is no longer configured`}}
	r := New(store, &stubEventStore{}, be, DefaultConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	task := domain.NewTask("run-1")
	task.TESTaskID = task.TaskID
	task.State = domain.StateRunning
	task.BackendState = json.RawMessage(`{"endpoint":"gone","remote_task_id":"R","system_logs":["kept"]}`)

	r.reconcileTask(context.Background(), task)

	var state map[string]any
	if err := json.Unmarshal(store.backendState, &state); err != nil {
		t.Fatalf("backend state %s: %v", store.backendState, err)
	}
	if state["remote_task_id"] != "R" || state["system_logs"] == nil ||
		state[backend.DetailFailureReason] != `endpoint "gone" is no longer configured` {
		t.Fatalf("backend state %s", store.backendState)
	}
}
