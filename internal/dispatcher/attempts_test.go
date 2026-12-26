package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"testing"

	"github.com/anuragxxd/conquest/internal/domain"
)

// attemptStore is a store that records capability attempts.
type attemptStore struct {
	*store
	current   map[string]int64
	log       []string
	assignErr error
}

func newAttemptStore(ids ...string) *attemptStore {
	return &attemptStore{store: newStore(ids...), current: map[string]int64{}}
}

func (s *attemptStore) BeginCapabilityAttempt(_ context.Context, id string) (int64, error) {
	s.current[id]++
	return s.current[id], nil
}

func (s *attemptStore) RevokeCapabilityAttempt(_ context.Context, id string, attempt int64) error {
	s.log = append(s.log, "revoke:"+strconv.FormatInt(attempt, 10))
	if s.current[id] == attempt {
		s.current[id]++
	}
	return nil
}

func (s *attemptStore) AssignBackendForAttempt(ctx context.Context, id, name, ref string, route json.RawMessage, attempt int64) (bool, error) {
	s.log = append(s.log, "assign:"+strconv.FormatInt(attempt, 10))
	if s.assignErr != nil {
		return false, s.assignErr
	}
	if s.current[id] != attempt || s.tasks[id].BackendRef != "" {
		return false, nil
	}
	return true, s.SetBackendAssignment(ctx, id, name, ref, route)
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// submitsAttempt makes the fake backend act as routing does: the task gets
// the next capability attempt before it is submitted.
func submitsAttempt(s *attemptStore, be *fakeBackend) {
	be.onSubmit = func(task *domain.Task) {
		n, _ := s.BeginCapabilityAttempt(context.Background(), task.TaskID)
		task.CapAttempt = n
	}
}

// The backend is recorded only for the task's current attempt.
func TestAssignmentForTheAttempt(t *testing.T) {
	s, be := newAttemptStore("t1"), &fakeBackend{}
	submitsAttempt(s, be)
	dispatchAll(t, New(s, s, &events{}, be, Config{}, discard()))

	if got := s.state("t1"); got != domain.StateInitializing {
		t.Fatalf("state = %s, want INITIALIZING", got)
	}
	if !slices.Equal(s.log, []string{"assign:1"}) {
		t.Errorf("calls = %v, want [assign:1]", s.log)
	}
}

// When a newer attempt began meanwhile (another dispatcher), this
// submission isn't recorded: it is canceled at the backend, and the task is
// left to the newer attempt.
func TestStaleAttemptIsCanceled(t *testing.T) {
	s, be := newAttemptStore("t1"), &fakeBackend{}
	be.onSubmit = func(task *domain.Task) {
		n, _ := s.BeginCapabilityAttempt(context.Background(), task.TaskID)
		task.CapAttempt = n
		_, _ = s.BeginCapabilityAttempt(context.Background(), task.TaskID) // the other dispatcher
	}
	dispatchAll(t, New(s, s, &events{}, be, Config{}, discard()))

	if len(be.cancelled) != 1 {
		t.Errorf("cancelled = %v, want the stale submission", be.cancelled)
	}
	if got := s.state("t1"); got != domain.StateQueued {
		t.Errorf("state = %s, want QUEUED (the newer attempt's)", got)
	}
	if s.tasks["t1"].BackendRef != "" {
		t.Errorf("stale submission recorded: %q", s.tasks["t1"].BackendRef)
	}
}

// A submission whose assignment can't be recorded is canceled, and its
// attempt revoked at once rather than at the end of the grace period.
func TestUnrecordedAssignmentRevokesTheAttempt(t *testing.T) {
	s, be := newAttemptStore("t1"), &fakeBackend{}
	s.assignErr = errors.New("connection reset")
	submitsAttempt(s, be)
	dispatchAll(t, New(s, s, &events{}, be, Config{}, discard()))

	if len(be.cancelled) != 1 {
		t.Errorf("cancelled = %v", be.cancelled)
	}
	if !slices.Equal(s.log, []string{"assign:1", "revoke:1"}) {
		t.Errorf("calls = %v, want [assign:1 revoke:1]", s.log)
	}
	if got := s.state("t1"); got != domain.StateSystemError {
		t.Errorf("state = %s, want SYSTEM_ERROR", got)
	}
}
