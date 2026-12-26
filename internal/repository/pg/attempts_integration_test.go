//go:build integration

package pg

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/repository"
)

var _ repository.CapabilityAttempts = (*TaskStore)(nil)

func TestCapabilityAttempts(t *testing.T) {
	ctx := context.Background()
	runs, tasks := testStores(t)
	run := domain.NewRun("NFL", "DSL2", "nextflow", "25.10.4", []byte(`{}`), "s3://b/o/", "v1", "s3://b/r/")
	if err := runs.Create(ctx, run); err != nil {
		t.Fatal(err)
	}
	task := domain.NewTask(run.RunID)
	task.TESTaskID = task.TaskID
	if err := tasks.Create(ctx, task); err != nil {
		t.Fatal(err)
	}

	// a new task has no attempt
	got, err := tasks.Get(ctx, task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CapAttempt != 0 || got.CapAttemptAge != nil {
		t.Fatalf("new task: attempt %d, age %v; want 0, nil", got.CapAttempt, got.CapAttemptAge)
	}

	// each begin gives the next number, and the age by the database's clock
	n1, err := tasks.BeginCapabilityAttempt(ctx, task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	n2, err := tasks.BeginCapabilityAttempt(ctx, task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if n1 != 1 || n2 != 2 {
		t.Fatalf("attempts %d, %d; want 1, 2", n1, n2)
	}
	got, err = tasks.Get(ctx, task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CapAttempt != 2 || got.CapAttemptAge == nil || *got.CapAttemptAge < 0 || *got.CapAttemptAge > time.Minute {
		t.Fatalf("after two begins: attempt %d, age %v", got.CapAttempt, got.CapAttemptAge)
	}

	// revoking an attempt that isn't current changes nothing
	if err := tasks.RevokeCapabilityAttempt(ctx, task.TaskID, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ = tasks.Get(ctx, task.TaskID); got.CapAttempt != 2 {
		t.Fatalf("revoking an old attempt moved the current one to %d", got.CapAttempt)
	}
	// revoking the current one makes it stale
	if err := tasks.RevokeCapabilityAttempt(ctx, task.TaskID, 2); err != nil {
		t.Fatal(err)
	}
	if got, _ = tasks.Get(ctx, task.TaskID); got.CapAttempt != 3 {
		t.Fatalf("after revoking attempt 2: current %d, want 3", got.CapAttempt)
	}

	// the assignment is recorded only for the current attempt
	n4, err := tasks.BeginCapabilityAttempt(ctx, task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := tasks.AssignBackendForAttempt(ctx, task.TaskID, "remote", "r-1", []byte(`{"chosen":"remote"}`), n4-1)
	if err != nil || ok {
		t.Fatalf("assignment for a stale attempt: ok %v, err %v", ok, err)
	}
	ok, err = tasks.AssignBackendForAttempt(ctx, task.TaskID, "remote", "r-2", []byte(`{"chosen":"remote"}`), n4)
	if err != nil || !ok {
		t.Fatalf("assignment for the current attempt: ok %v, err %v", ok, err)
	}
	// and once only
	ok, err = tasks.AssignBackendForAttempt(ctx, task.TaskID, "remote", "r-3", []byte(`{"chosen":"remote"}`), n4)
	if err != nil || ok {
		t.Fatalf("second assignment: ok %v, err %v", ok, err)
	}
	got, err = tasks.Get(ctx, task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.BackendName != "remote" || got.BackendRef != "r-2" {
		t.Fatalf("assignment = %s/%s, want remote/r-2", got.BackendName, got.BackendRef)
	}

	// with a backend recorded, no new attempt begins: the recorded
	// backend's capabilities stay current
	if _, err := tasks.BeginCapabilityAttempt(ctx, task.TaskID); !errors.Is(err, repository.ErrNoSubmissionPending) {
		t.Fatalf("begin after the assignment: err = %v", err)
	}
	if got, _ = tasks.Get(ctx, task.TaskID); got.CapAttempt != n4 {
		t.Fatalf("attempt moved to %d after the assignment", got.CapAttempt)
	}

	// nor for a task that left QUEUED
	other := domain.NewTask(run.RunID)
	other.TESTaskID = other.TaskID
	if err := tasks.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := tasks.UpdateState(ctx, other.TaskID, domain.StateQueued, domain.StateCanceled); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.BeginCapabilityAttempt(ctx, other.TaskID); !errors.Is(err, repository.ErrNoSubmissionPending) {
		t.Fatalf("begin for a canceled task: err = %v", err)
	}

	if _, err := tasks.BeginCapabilityAttempt(ctx, "no-such-task"); err == nil {
		t.Error("begin for an unknown task: no error")
	}
}
