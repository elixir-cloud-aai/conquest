//go:build integration

package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/anuragxxd/conquest/internal/domain"
)

// An error of a run that is being canceled ends it as CANCELED, not in the
// error state: the storage gateway refuses the tasks of canceled runs only.
func TestSetError_KeepsCancel(t *testing.T) {
	ctx := context.Background()
	runs, _ := testStores(t)
	for _, tc := range []struct{ from, want domain.State }{
		{domain.StateQueued, domain.StateSystemError},
		{domain.StateCanceling, domain.StateCanceled},
	} {
		run := newTestRun()
		if err := runs.Create(ctx, run); err != nil {
			t.Fatal(err)
		}
		if tc.from != domain.StateQueued {
			if err := runs.UpdateState(ctx, run.RunID, domain.StateQueued, tc.from); err != nil {
				t.Fatal(err)
			}
		}
		if err := runs.SetError(ctx, run.RunID, domain.StateSystemError, "submission failed"); err != nil {
			t.Fatal(err)
		}
		got, err := runs.Get(ctx, run.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != tc.want || got.FinishedAt == nil || got.ErrorSummary != "submission failed" {
			t.Errorf("from %s: state %s, finished %v, summary %q; want %s, finished, with the summary",
				tc.from, got.State, got.FinishedAt, got.ErrorSummary, tc.want)
		}
		// terminal now: a later error changes nothing
		if err := runs.SetError(ctx, run.RunID, domain.StateSystemError, "again"); !errors.Is(err, ErrConcurrentUpdate) {
			t.Errorf("from %s: second SetError = %v, want ErrConcurrentUpdate", tc.from, err)
		}
	}
}
