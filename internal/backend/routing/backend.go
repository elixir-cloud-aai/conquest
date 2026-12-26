package routing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/backend/remote"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/runbucket"
)

// RunLookup reads runs; repository.RunStore satisfies it.
type RunLookup interface {
	Get(ctx context.Context, runID string) (*domain.Run, error)
}

// Attempts records the tasks' capability attempts;
// repository.CapabilityAttempts (the task store) satisfies it.
type Attempts interface {
	BeginCapabilityAttempt(ctx context.Context, taskID string) (int64, error)
	RevokeCapabilityAttempt(ctx context.Context, taskID string, attempt int64) error
}

// Backend routes each task to the local backend or a remote endpoint, and
// sends later calls for the task to the backend that took it
// (task.BackendName).
type Backend struct {
	local    backend.TaskBackend
	remotes  map[string]backend.TaskBackend
	router   *router
	runs     RunLookup
	attempts Attempts
	log      *slog.Logger
	now      func() time.Time
}

var _ backend.TaskBackend = (*Backend)(nil)

// New creates a routing backend over the local backend and one remote
// backend per configured endpoint. bucket is Conquest's S3 bucket; storage
// (the storage gateway) may be nil if no endpoint uses it.
func New(cfg *Config, local backend.TaskBackend, runs RunLookup, bucket string, storage remote.Storage, log *slog.Logger) (*Backend, error) {
	remotes := map[string]backend.TaskBackend{}
	for _, ep := range cfg.Endpoints {
		if ep.S3URLStyle == remote.S3StyleGateway && storage == nil {
			return nil, fmt.Errorf("endpoint %s uses s3_url_style %q, but the storage gateway is not enabled", ep.Name, remote.S3StyleGateway)
		}
		remotes[ep.Name] = remote.New(ep, cfg.GatewayID, storage, log)
	}
	return newBackend(cfg, local, remotes, runs, bucket, log), nil
}

func newBackend(cfg *Config, local backend.TaskBackend, remotes map[string]backend.TaskBackend,
	runs RunLookup, bucket string, log *slog.Logger,
) *Backend {
	return &Backend{
		local:   local,
		remotes: remotes,
		router:  newRouter(cfg, bucket),
		runs:    runs,
		log:     log,
		now:     time.Now,
	}
}

// SetAttempts records a capability attempt per submission: each candidate
// gets capabilities of an attempt of its own, begun before its request
// leaves Conquest, and a refusal revokes them (internal/storagegw). Without
// it, capabilities are per task.
func (b *Backend) SetAttempts(a Attempts) { b.attempts = a }

// Submit routes the task and submits it. It sets task.BackendName,
// task.BackendRef and task.Route; the route is set on errors too.
//
// A backend that certainly refused the task is followed by the next
// candidate. If a remote endpoint may have created the task, Submit stops
// there: offering it elsewhere could run it twice.
func (b *Backend) Submit(ctx context.Context, task *domain.Task) error {
	run := b.runInfo(ctx, task.RunID)
	rec, err := b.router.decide(task, run, b.now())
	if rec != nil {
		defer func() { task.Route, _ = json.Marshal(rec) }()
	}
	if err != nil {
		return err
	}
	// for endpoints that name the user a task is for (on_behalf_of_header)
	ctx = remote.WithRunOwner(ctx, run.Owner)
	// for endpoints that forward run tags (forward_run_tags)
	ctx = remote.WithRunTags(ctx, run.Tags)

	var refusals []string // what the run's owner may read of each refusal
	for _, name := range rec.Candidates {
		target := b.local
		if name != Local {
			target = b.remotes[name]
		}
		task.BackendName, task.BackendRef = "", ""
		if b.attempts != nil {
			// before the request leaves Conquest, so that the endpoint
			// that accepts the task may stage at once
			n, err := b.attempts.BeginCapabilityAttempt(ctx, task.TaskID)
			if err != nil {
				rec.Attempts = append(rec.Attempts, Attempt{Backend: name, Outcome: "failed", Error: "capability attempt not recorded: " + err.Error()})
				return backend.Retryable(fmt.Errorf("begin capability attempt: %w", err))
			}
			task.CapAttempt = n
		}
		err := target.Submit(ctx, task)
		if err == nil {
			rec.Attempts = append(rec.Attempts, Attempt{Backend: name, Outcome: "accepted", CapAttempt: task.CapAttempt})
			rec.Chosen = name
			if name != Local {
				task.BackendName = name
			}
			b.log.Info("task routed",
				"task_id", task.TaskID, "backend", name, "rule", rec.Rule,
				"remote_task_id", task.BackendRef)
			return nil
		}
		var se *remote.SubmitError
		if name != Local && errors.As(err, &se) && se.Refused {
			rec.Attempts = append(rec.Attempts, Attempt{Backend: name, Outcome: "refused", Error: err.Error(), CapAttempt: task.CapAttempt})
			refusals = append(refusals, backend.OwnerReason(err))
			if rerr := b.revoke(ctx, task); rerr != nil {
				// the refusing endpoint's capabilities may still work: offer
				// the task to no other endpoint now
				return backend.Retryable(fmt.Errorf("revoke capability attempt after a refusal: %w", rerr))
			}
			b.log.Warn("endpoint refused task; trying next backend", "task_id", task.TaskID, "endpoint", name, "err", err)
			continue
		}
		if backend.IsRetryable(err) {
			// certainly not created (the local backend adopts a Job that
			// an earlier attempt created): the task may be submitted again
			rec.Attempts = append(rec.Attempts, Attempt{Backend: name, Outcome: "failed", Error: err.Error(), CapAttempt: task.CapAttempt})
			if rerr := b.revoke(ctx, task); rerr != nil {
				b.log.Warn("capability attempt not revoked", "task_id", task.TaskID, "err", rerr)
			}
			return err
		}
		// the endpoint may run the task: its attempt stays current
		rec.Attempts = append(rec.Attempts, Attempt{Backend: name, Outcome: "unknown", Error: err.Error(), CapAttempt: task.CapAttempt})
		if name != Local {
			task.BackendName = name
		}
		return err
	}
	// every candidate refused: nothing was created, so a later attempt may
	// find an endpoint that accepts it
	return backend.Retryable(&ownerError{
		error:  fmt.Errorf("no backend accepted the task (tried %v)", rec.Candidates),
		reason: "no backend accepted the task: " + strings.Join(refusals, "; "),
	})
}

// revoke ends the task's current capability attempt, if attempts are
// recorded.
func (b *Backend) revoke(ctx context.Context, task *domain.Task) error {
	if b.attempts == nil || task.CapAttempt == 0 {
		return nil
	}
	return b.attempts.RevokeCapabilityAttempt(ctx, task.TaskID, task.CapAttempt)
}

// Refresh asks the backend that took the task.
func (b *Backend) Refresh(ctx context.Context, task *domain.Task) (*backend.BackendStatus, error) {
	target, ok := b.backendFor(task)
	if !ok {
		return &backend.BackendStatus{
			Phase:         domain.StateSystemError,
			Reason:        fmt.Sprintf("endpoint %q is no longer configured", task.BackendName),
			FailureReason: fmt.Sprintf("endpoint %q is no longer configured", task.BackendName),
		}, nil
	}
	return target.Refresh(ctx, task)
}

// Cancel asks the backend that took the task.
func (b *Backend) Cancel(ctx context.Context, task *domain.Task) error {
	target, ok := b.backendFor(task)
	if !ok {
		b.log.Warn("cannot cancel task on unconfigured endpoint", "task_id", task.TaskID, "endpoint", task.BackendName)
		return nil
	}
	return target.Cancel(ctx, task)
}

// Remote returns the remote endpoint named name; false for the local
// backend and unknown names.
func (b *Backend) Remote(name string) (*remote.Backend, bool) {
	r, ok := b.remotes[name].(*remote.Backend)
	return r, ok
}

func (b *Backend) backendFor(task *domain.Task) (backend.TaskBackend, bool) {
	if task.BackendName == "" {
		return b.local, true
	}
	target, ok := b.remotes[task.BackendName]
	return target, ok
}

func (b *Backend) runInfo(ctx context.Context, runID string) runInfo {
	info := runInfo{Tags: map[string]string{}}
	if b.runs == nil || runID == "" {
		return info
	}
	run, err := b.runs.Get(ctx, runID)
	if err != nil {
		// Without the run, its bucket is unknown and no remote backend could
		// reach its objects: the task stays local.
		b.log.Warn("routing without run details", "run_id", runID, "err", err)
		info.NoBucket = "run's bucket unknown: run lookup failed"
		return info
	}
	info.Engine = run.WorkflowEngine
	info.Owner = run.Owner
	// as runbucket.Access: runs without a run root (stub runs of standalone
	// TES tasks) are in Conquest's bucket; an unreadable one keeps tasks
	// local, where the gateway would refuse them anyway
	if run.RunRootURI != "" {
		var err error
		if info.Bucket, err = runbucket.BucketOf(run.RunRootURI); err != nil {
			info.NoBucket = "run root names no bucket"
		}
	}
	var req struct {
		Tags map[string]string `json:"tags"`
	}
	if json.Unmarshal(run.RequestPayload, &req) == nil && req.Tags != nil {
		info.Tags = req.Tags
	}
	return info
}
