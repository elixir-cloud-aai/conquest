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
