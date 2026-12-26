package routing

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/backend/remote"
)

// fakeAttempts records attempts as the task store does: one counter per
// task, begun and revoked; log lists the calls in order.
type fakeAttempts struct {
	current   map[string]int64
	log       []string
	beginErr  error
	revokeErr error
}

func (f *fakeAttempts) BeginCapabilityAttempt(_ context.Context, taskID string) (int64, error) {
	if f.beginErr != nil {
		f.log = append(f.log, "begin:error")
		return 0, f.beginErr
	}
	f.current[taskID]++
	f.log = append(f.log, "begin:"+strconv.FormatInt(f.current[taskID], 10))
	return f.current[taskID], nil
}

func (f *fakeAttempts) RevokeCapabilityAttempt(_ context.Context, taskID string, attempt int64) error {
	f.log = append(f.log, "revoke:"+strconv.FormatInt(attempt, 10))
	if f.revokeErr != nil {
		return f.revokeErr
	}
	if f.current[taskID] == attempt {
		f.current[taskID]++
	}
	return nil
}

func withAttempts(b *Backend) *fakeAttempts {
	f := &fakeAttempts{current: map[string]int64{}}
	b.SetAttempts(f)
	return f
}

func refused(name string) error {
	return &remote.SubmitError{Endpoint: name, Refused: true, Err: errors.New("HTTP 503")}
}

// Each candidate gets an attempt of its own, begun before the request
// leaves Conquest; a refusal revokes its attempt before the next candidate,
// and the accepted attempt stays current.
func TestAttemptPerCandidate(t *testing.T) {
	b, local, funnel, tesk := setup(t, map[string]string{DataClassTag: "public"})
	att := withAttempts(b)
	tesk.submitErr = refused("tesk-b")
	task := taskWith(nfTask)

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if !slices.Equal(tesk.attempts, []int64{1}) || !slices.Equal(funnel.attempts, []int64{3}) || len(local.attempts) != 0 {
		t.Errorf("attempts seen: tesk-b %v, funnel-a %v, local %v", tesk.attempts, funnel.attempts, local.attempts)
	}
	if want := []string{"begin:1", "revoke:1", "begin:3"}; !slices.Equal(att.log, want) {
		t.Errorf("calls = %v, want %v", att.log, want)
	}
	if task.CapAttempt != 3 || att.current["t1"] != 3 {
		t.Errorf("current attempt: task %d, store %d; want 3", task.CapAttempt, att.current["t1"])
	}
	if rec := record(t, task); rec.Attempts[1].CapAttempt != 3 || rec.Attempts[0].CapAttempt != 1 {
		t.Errorf("record = %+v, want the attempts' numbers", rec)
	}
}

// When every candidate refused, no refused attempt stays current while the
// task waits for the next dispatch.
func TestAttemptAllRefused(t *testing.T) {
	b, local, funnel, tesk := setup(t, map[string]string{DataClassTag: "public"})
	att := withAttempts(b)
	tesk.submitErr, funnel.submitErr = refused("tesk-b"), refused("funnel-a")
	local.submitErr = backend.Retryable(errors.New("etcdserver: request timed out"))

	err := b.Submit(context.Background(), taskWith(nfTask))
	if !backend.IsRetryable(err) {
		t.Fatalf("err = %v, want retryable", err)
	}
	if want := []string{"begin:1", "revoke:1", "begin:3", "revoke:3", "begin:5", "revoke:5"}; !slices.Equal(att.log, want) {
		t.Errorf("calls = %v, want %v", att.log, want)
	}
	if att.current["t1"] != 6 {
		t.Errorf("current attempt %d: a refused attempt is still current", att.current["t1"])
	}
}

// A failed begin stops routing before anything is sent: no capability of an
// unrecorded attempt leaves Conquest.
func TestAttemptBeginFails(t *testing.T) {
	b, local, funnel, tesk := setup(t, map[string]string{DataClassTag: "public"})
	att := withAttempts(b)
	att.beginErr = errors.New("database is read-only")

	err := b.Submit(context.Background(), taskWith(nfTask))
	if !backend.IsRetryable(err) {
		t.Fatalf("err = %v, want retryable: nothing was sent", err)
	}
	if len(tesk.submitted)+len(funnel.submitted)+len(local.submitted) != 0 {
		t.Errorf("submitted although the attempt wasn't recorded")
	}
}

// A refusal whose revocation can't be written stops routing: the next
// candidate isn't tried while the refused attempt may still be current.
func TestAttemptRevokeFails(t *testing.T) {
	b, local, funnel, tesk := setup(t, map[string]string{DataClassTag: "public"})
	att := withAttempts(b)
	att.revokeErr = errors.New("statement timeout")
	tesk.submitErr = refused("tesk-b")

	err := b.Submit(context.Background(), taskWith(nfTask))
	if !backend.IsRetryable(err) {
		t.Fatalf("err = %v, want retryable", err)
	}
	if len(funnel.submitted)+len(local.submitted) != 0 {
		t.Errorf("next candidate tried although the refused attempt wasn't revoked")
	}
	if want := []string{"begin:1", "revoke:1"}; !slices.Equal(att.log, want) {
		t.Errorf("calls = %v, want %v", att.log, want)
	}
}

// An unknown outcome keeps the attempt current: the endpoint may run the
// task.
func TestAttemptUnknownOutcomeStaysCurrent(t *testing.T) {
	b, _, _, tesk := setup(t, map[string]string{DataClassTag: "public"})
	att := withAttempts(b)
	tesk.submitErr = &remote.SubmitError{Endpoint: "tesk-b", Refused: false, Err: errors.New("HTTP 502")}

	if err := b.Submit(context.Background(), taskWith(nfTask)); err == nil {
		t.Fatal("no error")
	}
	if want := []string{"begin:1"}; !slices.Equal(att.log, want) {
		t.Errorf("calls = %v, want %v", att.log, want)
	}
}

// Without attempt records (no task store given), routing works as before
// and mints capabilities without an attempt.
func TestNoAttemptRecords(t *testing.T) {
	b, _, _, tesk := setup(t, map[string]string{DataClassTag: "public"})
	task := taskWith(nfTask)
	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tesk.attempts, []int64{0}) {
		t.Errorf("attempts = %v, want [0]", tesk.attempts)
	}
}
