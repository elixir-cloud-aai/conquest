// Package tasklogs stores the executors' output of tasks that ended with
// their runs, so that the runs' owners can read it (generic-issues#204).
//
// Remote TES endpoints report each executor's stdout and stderr in a
// task's FULL view, which the remote backend reads when the task ends
// (backend.BackendStatus.ExecutorLogs). When the reconciler sees a task
// end, the Store writes each non-empty stream under the run's logs, at
// logs/tasks/<task ID>/attempt-<NNN>/executor-<n>.<stdout|stderr>.log,
// where the run-files route serves it to the run's owner, and notes the
// stored keys in the task's details. WES task logs name only keys that
// were stored. Where storing fails, the run is unaffected: the task's
// details say why.
package tasklogs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/runbucket"
	"github.com/anuragxxd/conquest/internal/storage"
)

// Keys of the outcome in a task's backend details.
const (
	// DetailKey lists, per executor, the keys of its stored streams
	// relative to the run's root ("" where none was stored).
	DetailKey = "executor_logs"
	// DetailError says why not all streams were stored.
	DetailError = "executor_logs_error"
)

// prefix is where task logs go, relative to the run's root.
const prefix = "logs/tasks/"

// DefaultTimeout bounds storing the output of one task. The reconciler
// waits for it, as it waits for each task's status lookup.
const DefaultTimeout = 10 * time.Second

// Runs reads runs regardless of their owner; controller.RunController
// satisfies it with a context without an ownership scope.
type Runs interface {
	Run(ctx context.Context, runID string) (*domain.Run, error)
	LayoutOf(run *domain.Run) storage.Layout
}

// Objects gives a run's bucket and a client with the run's credentials;
// runbucket.Access satisfies it.
type Objects interface {
	Client(ctx context.Context, runID string) (string, runbucket.Client, error)
}

// Config configures a Store.
type Config struct {
	// Off stops storing output (CONQUEST_TASK_LOGS=false); TaskLogs still
	// names what was stored before.
	Off bool
	// Timeout bounds storing one task's output; zero: DefaultTimeout.
	Timeout time.Duration
}

// Store stores the executors' output of tasks that ended.
type Store struct {
	cfg     Config
	runs    Runs
	objects Objects
	log     *slog.Logger
}

// New returns a Store. Without objects (no run storage) it is off.
func New(cfg Config, runs Runs, objects Objects, log *slog.Logger) *Store {
	if objects == nil {
		cfg.Off = true
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if log == nil {
		log = slog.Default()
	}
	return &Store{cfg: cfg, runs: runs, objects: objects, log: log}
}

// Off reports whether the Store stores no output.
func (s *Store) Off() bool { return s.cfg.Off }

// executorKeys are the stored streams of one executor, relative to the
// run's root.
type executorKeys struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

// TaskEnded stores the executors' output of a task that reached a final
// state, and notes the stored keys (DetailKey) and, if not all were
// stored, why (DetailError) in status.Details. It implements
// reconciler.TaskObserver.
func (s *Store) TaskEnded(ctx context.Context, task *domain.Task, status *backend.BackendStatus) {
	if s.cfg.Off || (len(status.ExecutorLogs) == 0 && status.ExecutorLogsError == "") {
		return
	}
	if status.Details == nil {
		status.Details = map[string]any{}
	}
	if len(status.ExecutorLogs) == 0 {
		status.Details[DetailError] = status.ExecutorLogsError
		return
	}
	keys, err := s.store(ctx, task, status.ExecutorLogs)
	if stored(keys) {
		status.Details[DetailKey] = keys
	}
	if err != nil {
		// owners see the reason only; the cause (addresses, auth errors)
		// goes to the server log
		status.Details[DetailError] = reason(err)
		s.log.Warn("task executor logs not stored", "task_id", task.TaskID, "run_id", task.RunID, "err", err)
		return
	}
	s.log.Info("task executor logs stored", "task_id", task.TaskID, "run_id", task.RunID)
}

func stored(keys []executorKeys) bool {
	for _, k := range keys {
		if k.Stdout != "" || k.Stderr != "" {
			return true
		}
	}
	return false
}

// failure is an error with a reason fit for the run's owner.
type failure struct {
	reason string
	cause  error
}

func (f *failure) Error() string {
	if f.cause == nil {
		return f.reason
	}
	return f.reason + ": " + f.cause.Error()
}

func (f *failure) Unwrap() error { return f.cause }

// reason returns what an owner may read about err.
func reason(err error) string {
	var f *failure
	if errors.As(err, &f) {
		return f.reason
	}
	return "internal error"
}

// store writes the non-empty streams and returns, per executor, the keys
// it stored, also when it fails part way.
func (s *Store) store(ctx context.Context, task *domain.Task, logs []backend.ExecutorLog) ([]executorKeys, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	run, err := s.runs.Run(ctx, task.RunID)
	if err != nil {
		return nil, &failure{reason: "run storage unavailable", cause: err}
	}
	if run == nil {
		return nil, &failure{reason: "run not found"}
	}
	if run.DataDeletedAt != nil {
		// never recreate objects of a run whose data retention deleted
		return nil, &failure{reason: "run data deleted"}
	}
	bucket, client, err := s.objects.Client(ctx, run.RunID)
	if err != nil {
		return nil, &failure{reason: "run storage unavailable", cause: err}
	}
	root := s.runs.LayoutOf(run).RunRoot(run.RunID)
	keys := make([]executorKeys, len(logs))
	for i, l := range logs {
		for _, out := range []struct {
			stream storage.Stream
			data   string
			key    *string
		}{
			{storage.StreamStdout, l.Stdout, &keys[i].Stdout},
			{storage.StreamStderr, l.Stderr, &keys[i].Stderr},
		} {
			if out.data == "" {
				continue
			}
			key := storage.TaskLogKey(task.TaskID, int(task.Attempt), i, out.stream)
			if err := client.Put(ctx, bucket, root+key, strings.NewReader(out.data), int64(len(out.data))); err != nil {
				return keys, &failure{reason: "run storage unavailable", cause: err}
			}
			*out.key = key
		}
	}
	return keys, nil
}

// TaskLogs returns the keys, relative to the run's root, of the stored
// stdout and stderr of the task's last executor ("" if none), and system
// log lines about them: why not all were stored.
func (s *Store) TaskLogs(task *domain.Task) (stdout, stderr string, systemLogs []string) {
	// tags as DetailKey and DetailError
	var details struct {
		Keys  []executorKeys `json:"executor_logs"`
		Error string         `json:"executor_logs_error"`
	}
	if len(task.BackendState) == 0 || json.Unmarshal(task.BackendState, &details) != nil {
		return "", "", nil
	}
	if n := len(details.Keys); n > 0 {
		stdout, stderr = ownKey(details.Keys[n-1].Stdout), ownKey(details.Keys[n-1].Stderr)
	}
	if details.Error != "" {
		systemLogs = []string{"executor logs not stored: " + details.Error}
	}
	return stdout, stderr, systemLogs
}

// ownKey returns key if it is under the task logs, "" otherwise.
func ownKey(key string) string {
	if !strings.HasPrefix(key, prefix) || strings.Contains(key, "..") {
		return ""
	}
	return key
}
