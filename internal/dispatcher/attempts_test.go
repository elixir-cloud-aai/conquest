package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"testing"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/repository"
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
	if s.tasks[id].State != domain.StateQueued || s.tasks[id].BackendRef != "" {
		return 0, repository.ErrNoSubmissionPending
	}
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
	if !slices.Equal(s.log, []string{"assign:1", "revoke:1"}) {
		t.Errorf("calls = %v, want the stale attempt revoked too", s.log)
	}
}

// A claim whose routing finds the task taken (its begin was refused) leaves
// the task as it is: the backend another submission recorded stays, and
// nothing is retried.
func TestOvertakenClaimLeavesTheTask(t *testing.T) {
	s, be := newAttemptStore("t1"), &fakeBackend{}
	be.results = []error{backend.Retryable(fmt.Errorf("begin capability attempt: %w", repository.ErrNoSubmissionPending))}
	be.onSubmit = func(task *domain.Task) {
		// the other dispatcher recorded its backend meanwhile
		s.mu.Lock()
		s.tasks[task.TaskID].BackendName, s.tasks[task.TaskID].BackendRef = "x", "x-ref"
		s.mu.Unlock()
		task.BackendName, task.Route = "y", json.RawMessage(`{"chosen":""}`)
	}
	dispatchAll(t, New(s, s, &events{}, be, Config{}, discard()))

	if got := s.tasks["t1"]; got.BackendName != "x" || got.BackendRef != "x-ref" {
		t.Errorf("assignment = %s/%s, want the other submission's x/x-ref", got.BackendName, got.BackendRef)
	}
	if len(s.deferred) != 0 || s.state("t1") != domain.StateQueued {
		t.Errorf("deferred %v, state %s: the claim acted on a task no longer its", s.deferred, s.state("t1"))
	}
}

// A claim whose submission fails after another submission took the task
// (it began a newer attempt and recorded its backend) leaves the task as it
// is: neither the backend nor the state is the failed claim's to change.
func TestFailedSubmissionOfAnOvertakenClaim(t *testing.T) {
	s, be := newAttemptStore("t1"), &fakeBackend{}
	be.results = []error{errors.New("endpoint x outcome unknown: timeout")}
	be.onSubmit = func(task *domain.Task) {
		n, _ := s.BeginCapabilityAttempt(context.Background(), task.TaskID)
		task.CapAttempt, task.BackendName, task.Route = n, "x", json.RawMessage(`{"chosen":""}`)
		// the other dispatcher begins attempt 2 and records y
		m, _ := s.BeginCapabilityAttempt(context.Background(), task.TaskID)
		_, _ = s.AssignBackendForAttempt(context.Background(), task.TaskID, "y", "y-ref", nil, m)
	}
	dispatchAll(t, New(s, s, &events{}, be, Config{}, discard()))

	if got := s.tasks["t1"]; got.BackendName != "y" || got.BackendRef != "y-ref" {
		t.Errorf("assignment = %s/%s, want the other submission's y/y-ref", got.BackendName, got.BackendRef)
	}
	if got := s.state("t1"); got != domain.StateQueued {
		t.Errorf("state = %s: the failed claim changed a task it no longer owns", got)
	}
}

// Once a backend is recorded, no later submission (a dispatcher whose lease
// expired meanwhile) gets an attempt: the recorded backend's capabilities
// stay current, and nothing is sent elsewhere.
func TestNoAttemptAfterAssignment(t *testing.T) {
	s, be := newAttemptStore("t1"), &fakeBackend{}
	submitsAttempt(s, be)
	dispatchAll(t, New(s, s, &events{}, be, Config{}, discard()))
	if s.current["t1"] != 1 {
		t.Fatalf("attempt %d after the first dispatch", s.current["t1"])
	}
	s.tasks["t1"].State = domain.StateQueued // a late claim's view
	if _, err := s.BeginCapabilityAttempt(context.Background(), "t1"); !errors.Is(err, repository.ErrNoSubmissionPending) {
		t.Fatalf("begin after the assignment: err = %v", err)
	}
	if s.current["t1"] != 1 {
		t.Errorf("the recorded backend's attempt moved to %d", s.current["t1"])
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
