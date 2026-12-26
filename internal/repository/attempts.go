package repository

import (
	"context"

	"github.com/anuragxxd/conquest/internal/domain"
)

// AssignBackend records the backend that took a submitted task: for the
// task's capability attempt only (CapabilityAttempts.AssignBackendForAttempt)
// where the store records attempts and the submission had one, else
// unconditionally (TaskStore.SetBackendAssignment). It reports whether it
// recorded it; false: a newer attempt began meanwhile, or a backend is
// already recorded.
func AssignBackend(ctx context.Context, tasks TaskStore, task *domain.Task) (bool, error) {
	if attempts, ok := tasks.(CapabilityAttempts); ok && task.CapAttempt != 0 {
		return attempts.AssignBackendForAttempt(ctx, task.TaskID, task.BackendName, task.BackendRef, task.Route, task.CapAttempt)
	}
	return true, tasks.SetBackendAssignment(ctx, task.TaskID, task.BackendName, task.BackendRef, task.Route)
}

// RevokeAttempt ends the capability attempt of a submission that won't run
// (its backend wasn't recorded, or it was canceled), if the store records
// attempts and it is still the task's current one.
func RevokeAttempt(ctx context.Context, tasks TaskStore, task *domain.Task) error {
	if attempts, ok := tasks.(CapabilityAttempts); ok && task.CapAttempt != 0 {
		return attempts.RevokeCapabilityAttempt(ctx, task.TaskID, task.CapAttempt)
	}
	return nil
}
