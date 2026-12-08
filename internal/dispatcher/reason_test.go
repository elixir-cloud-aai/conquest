package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/domain"
)

func (s *store) SetBackendState(_ context.Context, id string, state json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[id].BackendState = state
	return nil
}

// failureReason returns the task's stored failure reason.
func (s *store) failureReason(t *testing.T, id string) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var details map[string]any
	if bs := s.tasks[id].BackendState; len(bs) > 0 {
		if err := json.Unmarshal(bs, &details); err != nil {
			t.Fatalf("backend state %s: %v", bs, err)
		}
	}
	reason, _ := details[backend.DetailFailureReason].(string)
	return reason
}

// submitErr is a failed submission with an owner-safe reason, like
// remote.SubmitError.
type submitErr struct{}

func (submitErr) Error() string {
	return `endpoint protes outcome unknown: HTTP 502: {"detail": "upstream http://10.0.0.9:8080"}`
}
func (submitErr) OwnerReason() string { return "endpoint protes outcome unknown: HTTP 502" }

func TestFailedSubmissionKeepsAReasonForTheOwner(t *testing.T) {
	s := newStore("t1")
	s.tasks["t1"].BackendState = json.RawMessage(`{"kept":"yes"}`)
	be := &fakeBackend{results: []error{submitErr{}}}
	ev := &events{}

	dispatchAll(t, newDispatcher(s, ev, be, Config{}))

	if got := s.state("t1"); got != domain.StateSystemError {
		t.Fatalf("state = %s, want SYSTEM_ERROR", got)
	}
	if got, want := s.failureReason(t, "t1"), "submission failed: endpoint protes outcome unknown: HTTP 502"; got != want {
		t.Fatalf("failure reason = %q, want %q", got, want)
	}
	var details map[string]any
	_ = json.Unmarshal(s.tasks["t1"].BackendState, &details)
	if details["kept"] != "yes" {
		t.Fatalf("other backend details lost: %s", s.tasks["t1"].BackendState)
	}
	// the event keeps the full error, for operators
	var p domain.StateChangePayload
	full := "submission failed: " + submitErr{}.Error()
	if len(ev.list) != 1 || json.Unmarshal(ev.list[0].Payload, &p) != nil || p.Reason != full {
		t.Fatalf("events = %+v", ev.list)
	}
}

func TestFailedSubmissionHidesCausesWithoutAnOwnerReason(t *testing.T) {
	s, be := newStore("t1"), &fakeBackend{results: []error{errors.New("dial tcp 10.0.0.1:6443: i/o timeout")}}

	dispatchAll(t, newDispatcher(s, &events{}, be, Config{}))

	if got, want := s.failureReason(t, "t1"), "submission failed: internal error"; got != want {
		t.Fatalf("failure reason = %q, want %q", got, want)
	}
}

func TestRetriedSubmissionKeepsTheLastReason(t *testing.T) {
	retryable := backend.Retryable(submitErr{})
	s, be := newStore("t1"), &fakeBackend{results: []error{retryable, retryable}}
	now := time.Now()
	s.clock = func() time.Time { return now }
	d := newDispatcher(s, &events{}, be, Config{MaxAttempts: 2})
	d.now = s.clock

	dispatchAll(t, d)
	if got := s.failureReason(t, "t1"); got != "" {
		t.Fatalf("a task that is retried has a failure reason: %q", got)
	}
	now = now.Add(time.Hour)
	dispatchAll(t, d)

	if got, want := s.failureReason(t, "t1"), "submission failed after 2 attempts: endpoint protes outcome unknown: HTTP 502"; got != want {
		t.Fatalf("failure reason = %q, want %q", got, want)
	}
}

func TestCancelledTaskGetsNoFailureReason(t *testing.T) {
	s := newStore("t1")
	be := &fakeBackend{
		results:  []error{submitErr{}},
		onSubmit: func(*domain.Task) { s.mu.Lock(); s.tasks["t1"].State = domain.StateCanceled; s.mu.Unlock() },
	}

	dispatchAll(t, newDispatcher(s, &events{}, be, Config{}))

	if got := s.failureReason(t, "t1"); got != "" {
		t.Fatalf("a cancelled task has a failure reason: %q", got)
	}
}
