package storagegw

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/anuragxxd/conquest/internal/domain"
)

// runStates answers for run "a" and records the runs asked for.
type runStates struct {
	state domain.State
	err   error
	asked []string
}

func (r *runStates) GetStatus(_ context.Context, runID string) (domain.State, error) {
	r.asked = append(r.asked, runID)
	if r.err != nil {
		return "", r.err
	}
	return r.state, nil
}

// runTask is an active task of run "a".
func runTask() *domain.Task {
	task := activeTask()
	task.RunID = "a"
	return task
}

// runGateway serves task, of a run in the state states reports.
func runGateway(t *testing.T, task *domain.Task, states *runStates) (*Gateway, *presigner, http.Handler) {
	t.Helper()
	gw, p, h := newGateway(t, task)
	gw.runStates = states
	return gw, p, h
}

// Once a run is canceled, its tasks' capabilities get 410 whatever the
// tasks' own states: they are still running if their backend's cancel
// failed, and may have completed within the grace period.
func TestCanceledRunRevokesAtOnce(t *testing.T) {
	for _, runState := range []domain.State{domain.StateCanceling, domain.StateCanceled} {
		for _, taskState := range []domain.State{domain.StateQueued, domain.StateInitializing, domain.StateRunning,
			domain.StatePaused, domain.StateUnknown, domain.StateComplete, domain.StateExecutorError, domain.StateSystemError,
			domain.StatePreempted, domain.StateCanceled} {
			task := attemptTask(1, age(time.Second), true)
			task.RunID, task.State, task.UpdatedAt = "a", taskState, time.Now()
			gw, p, h := runGateway(t, task, &runStates{state: runState})
			in, out := "run/work/ab/.command.sh", "run/work/ab/.exitcode"
			for name, req := range map[string]struct{ method, url string }{
				"task-wide GET":  {http.MethodGet, taskURL(gw, "t1", "conquest", in)},
				"task-wide PUT":  {http.MethodPut, taskURL(gw, "t1", "conquest", out)},
				"remote GET":     {http.MethodGet, gw.EntryURL("t1", "conquest", in, Grant{Attempt: 1})},
				"remote HEAD":    {http.MethodHead, gw.EntryURL("t1", "conquest", in, Grant{Attempt: 1})},
				"remote PUT":     {http.MethodPut, gw.EntryURL("t1", "conquest", out, Grant{Write: true, Attempt: 1})},
				"not in request": {http.MethodGet, taskURL(gw, "t1", "conquest", "run/other")},
			} {
				if rec := do(t, h, req.method, req.url); rec.Code != http.StatusGone {
					t.Errorf("run %s, task %s, %s: status = %d, want 410", runState, taskState, name, rec.Code)
				}
			}
			if len(p.calls) != 0 {
				t.Errorf("run %s, task %s: presigned %v", runState, taskState, p.calls)
			}
		}
	}
}

// Canceling a run closes listings too, before its storage is looked up: the
// run's bucket may be gone.
func TestCanceledRunClosesRunStorage(t *testing.T) {
	gw, _, store, h := runStorageGateway(t, errors.New("no bucket"))
	gw.runStates = &runStates{state: domain.StateCanceled}
	for _, key := range []string{"run/in.txt", "run/dir/"} {
		if rec := do(t, h, http.MethodGet, taskURL(gw, "t1", "run-a", key)); rec.Code != http.StatusGone {
			t.Errorf("%s: status = %d, want 410", key, rec.Code)
		}
	}
	if len(store.calls)+len(store.listed) != 0 {
		t.Errorf("presigned %v, listed %v", store.calls, store.listed)
	}
}

// In every other state of the run, the task's own state decides: a runner
// that ended may leave tasks that still stage out.
func TestOtherRunStatesKeepAccess(t *testing.T) {
	for _, state := range domain.AllStates {
		if state == domain.StateCanceling || state == domain.StateCanceled {
			continue
		}
		states := &runStates{state: state}
		gw, _, h := runGateway(t, runTask(), states)
		if rec := do(t, h, http.MethodPut, taskURL(gw, "t1", "conquest", "run/work/ab/.exitcode")); rec.Code != http.StatusTemporaryRedirect {
			t.Errorf("run %s: status = %d, want 307", state, rec.Code)
		}
		if len(states.asked) != 1 || states.asked[0] != "a" {
			t.Errorf("run %s: asked for the state of %v, want run a once", state, states.asked)
		}
	}
}

// If the run's state can't be read, nothing is served; 502 lets filers
// retry.
func TestRunStateFailsClosed(t *testing.T) {
	gw, p, h := runGateway(t, runTask(), &runStates{err: errors.New("database down")})
	if rec := do(t, h, http.MethodGet, taskURL(gw, "t1", "conquest", "run/work/ab/.command.sh")); rec.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", rec.Code)
	}
	if len(p.calls) != 0 {
		t.Errorf("presigned %v", p.calls)
	}
}

// The run's state is read only where it can matter: not for tasks without a
// run, nor for requests that the task itself or the token refuses.
func TestRunStateReadOnlyWhenNeeded(t *testing.T) {
	ended := runTask()
	ended.State = domain.StateCanceled
	overtaken := runTask()
	overtaken.CapAttempt = 2
	for name, tc := range map[string]struct {
		task *domain.Task
		url  func(*Gateway) string
		want int
	}{
		"no run":        {activeTask(), nil, http.StatusTemporaryRedirect},
		"canceled task": {ended, nil, http.StatusGone},
		"earlier attempt": {overtaken, func(gw *Gateway) string {
			return gw.EntryURL("t1", "conquest", "run/work/ab/.command.sh", Grant{Attempt: 1})
		}, http.StatusGone},
		"forged token": {runTask(), func(gw *Gateway) string {
			return gw.cfg.PublicURL + RoutePrefix + "/t1/conquest/run/work/ab/.command.sh?cap=k.t..x"
		}, http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			states := &runStates{state: domain.StateRunning}
			gw, _, h := runGateway(t, tc.task, states)
			u := taskURL(gw, "t1", "conquest", "run/work/ab/.command.sh")
			if tc.url != nil {
				u = tc.url(gw)
			}
			if rec := do(t, h, http.MethodGet, u); rec.Code != tc.want {
				t.Errorf("status = %d, want %d", rec.Code, tc.want)
			}
			if len(states.asked) != 0 {
				t.Errorf("asked for the state of %v", states.asked)
			}
		})
	}
}

// A gateway that can't read run states would serve canceled runs: refused.
func TestNewNeedsRunStates(t *testing.T) {
	cfg := Config{PublicURL: "https://c.example.org", Secret: secret, Buckets: []string{"b"}}
	if _, err := New(cfg, tasks{}, nil, &presigner{}, nil); err == nil {
		t.Error("want an error without run states")
	}
}
