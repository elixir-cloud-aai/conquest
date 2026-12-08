// Package provenance attaches the provenance record of each remote task
// to its run, so that the run's owner can read it (generic-issues#197).
//
// Conquest sends tasks to remote TES endpoints with its own credentials,
// so it, not the run's owner, owns them there; a gateway such as proTES
// shows a task's provenance (routing, backend attempts) to its owner only.
// When a remote task ends, the Attacher fetches the record from the
// endpoint (GET <endpoint>/tasks/<id>/provenance) and stores it under the
// run's outputs, where the run-files route serves it to the run's owner.
// Where the endpoint has none, or the fetch fails, the run is unaffected:
// the task's details say why nothing was attached.
//
// DescribeTask gives the WES task log fields that point to the remote
// task: its URL at the endpoint, its state, endpoint and provenance.
package provenance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/runbucket"
	"github.com/anuragxxd/conquest/internal/storage"
)

// Keys of the provenance outcome in a task's backend details.
const (
	// DetailKey is the stored record's key, relative to the run's root.
	DetailKey = "provenance"
	// DetailError says why no record was attached.
	DetailError = "provenance_error"
)

// prefix is where records go, relative to the run's root: below the
// outputs, which the run-files route serves.
const prefix = "outputs/provenance/"

// MaxRecord is the size from which a record counts as too large: the
// remote backend reads no more of a response (4 MiB).
const MaxRecord = 4 << 20

// DefaultTimeout bounds the fetch and the store of one record. The
// reconciler waits for it, as it waits for each task's status lookup.
const DefaultTimeout = 10 * time.Second

// Endpoint is a remote TES endpoint; remote.Backend satisfies it.
type Endpoint interface {
	// Provenance returns the body and status of GET
	// <endpoint>/tasks/<id>/provenance; err only without a response.
	Provenance(ctx context.Context, remoteTaskID string) ([]byte, int, error)
	// TaskURL returns the endpoint's URL of a remote task.
	TaskURL(remoteTaskID string) string
}

// Endpoints returns the remote endpoint with a name.
type Endpoints func(name string) (Endpoint, bool)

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

// Config configures an Attacher.
type Config struct {
	// Off stops fetching records (CONQUEST_TASK_PROVENANCE=false);
	// DescribeTask still describes tasks.
	Off bool
	// Timeout bounds the fetch and the store of one record; zero:
	// DefaultTimeout.
	Timeout time.Duration
}

// Attacher attaches the provenance of remote tasks to their runs.
type Attacher struct {
	cfg        Config
	endpoints  Endpoints
	runs       Runs
	objects    Objects
	log        *slog.Logger
	retryDelay time.Duration
}

// New returns an Attacher. Without objects (no run storage) it is off.
func New(cfg Config, endpoints Endpoints, runs Runs, objects Objects, log *slog.Logger) *Attacher {
	if objects == nil {
		cfg.Off = true
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if endpoints == nil {
		endpoints = func(string) (Endpoint, bool) { return nil, false }
	}
	if log == nil {
		log = slog.Default()
	}
	return &Attacher{cfg: cfg, endpoints: endpoints, runs: runs, objects: objects, log: log, retryDelay: time.Second}
}

// Off reports whether the Attacher fetches no records.
func (a *Attacher) Off() bool { return a.cfg.Off }

var unsafe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// Key returns where a task's record goes, relative to its run's root:
// outputs/provenance/<task ID>/attempt-<NNN>.json.
func Key(task *domain.Task) string {
	id := unsafe.ReplaceAllString(task.TaskID, "_")
	if id == "" || id == "." || id == ".." {
		id = "_"
	}
	return fmt.Sprintf("%s%s/attempt-%03d.json", prefix, id, task.Attempt)
}

// TaskEnded attaches the record of a remote task that reached a final
// state, and notes the outcome in status.Details (DetailKey or
// DetailError). It implements reconciler.TaskObserver.
func (a *Attacher) TaskEnded(ctx context.Context, task *domain.Task, status *backend.BackendStatus) {
	if a.cfg.Off || task.BackendName == "" || task.BackendRef == "" {
		return
	}
	if status.Details == nil {
		status.Details = map[string]any{}
	}
	key, err := a.attach(ctx, task)
	if err != nil {
		// owners see the reason only; the cause (addresses, auth errors)
		// goes to the server log
		status.Details[DetailError] = reason(err)
		a.log.Warn("task provenance not attached", "task_id", task.TaskID, "run_id", task.RunID,
			"endpoint", task.BackendName, "err", err)
		return
	}
	status.Details[DetailKey] = key
	a.log.Info("task provenance attached", "task_id", task.TaskID, "run_id", task.RunID, "key", key)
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

func (a *Attacher) attach(ctx context.Context, task *domain.Task) (string, error) {
	ep, ok := a.endpoints(task.BackendName)
	if !ok {
		return "", &failure{reason: fmt.Sprintf("endpoint %s is not configured", task.BackendName)}
	}
	ctx, cancel := context.WithTimeout(ctx, a.cfg.Timeout)
	defer cancel()
	// the run first: no request to the endpoint for a record with nowhere
	// to go
	run, err := a.runs.Run(ctx, task.RunID)
	if err != nil {
		return "", &failure{reason: "run storage unavailable", cause: err}
	}
	if run == nil {
		return "", &failure{reason: "run not found"}
	}
	if run.DataDeletedAt != nil {
		// never recreate objects of a run whose data retention deleted
		return "", &failure{reason: "run data deleted"}
	}
	body, err := a.fetch(ctx, ep, task.BackendRef)
	if err != nil {
		return "", err
	}
	bucket, client, err := a.objects.Client(ctx, run.RunID)
	if err != nil {
		return "", &failure{reason: "run storage unavailable", cause: err}
	}
	key := Key(task)
	full := a.runs.LayoutOf(run).RunRoot(run.RunID) + key
	if err := client.Put(ctx, bucket, full, bytes.NewReader(body), int64(len(body))); err != nil {
		return "", &failure{reason: "run storage unavailable", cause: err}
	}
	return key, nil
}

// fetch reads the record, with one retry after a failure that may pass
// (no response, 429, 5xx except 501).
func (a *Attacher) fetch(ctx context.Context, ep Endpoint, id string) ([]byte, error) {
	var err error
	for try := 0; try < 2; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return nil, err
			case <-time.After(a.retryDelay):
			}
		}
		var body []byte
		var status int
		var transient bool
		body, status, err = ep.Provenance(ctx, id)
		body, transient, err = outcome(body, status, err)
		if err == nil {
			return body, nil
		}
		if !transient {
			return nil, err
		}
	}
	return nil, err
}

// outcome maps one answer to the record or an error, and whether a retry
// may help.
func outcome(body []byte, status int, err error) ([]byte, bool, error) {
	switch {
	case err != nil:
		return nil, true, &failure{reason: "endpoint unreachable", cause: err}
	case status == http.StatusOK:
		if len(body) >= MaxRecord {
			// the remote backend reads at most this much: likely cut off
			return nil, false, &failure{reason: "endpoint's provenance is too large"}
		}
		if !json.Valid(body) {
			return nil, false, &failure{reason: "endpoint's provenance is not JSON"}
		}
		return body, false, nil
	case status == http.StatusNotFound || status == http.StatusNotImplemented ||
		status == http.StatusMethodNotAllowed:
		return nil, false, &failure{reason: fmt.Sprintf("endpoint has no provenance for the task (HTTP %d)", status)}
	case status == http.StatusTooManyRequests || status >= 500:
		return nil, true, &failure{reason: fmt.Sprintf("endpoint failed to give the provenance (HTTP %d)", status)}
	default:
		return nil, false, &failure{reason: fmt.Sprintf("endpoint refused the provenance request (HTTP %d)", status)}
	}
}

// DescribeTask returns the WES task log fields of a task: the remote
// task's URL at its endpoint ("" for local tasks and unknown endpoints),
// system log lines with its state, endpoint ("none" while no backend has
// taken it), remote task ID, why it failed, the endpoint's system log
// lines and, if no record was attached, why, and the attached record's
// key relative to the run's root ("" if none).
func (a *Attacher) DescribeTask(task *domain.Task) (tesURI string, systemLogs []string, provenanceKey string) {
	var details map[string]any
	if len(task.BackendState) > 0 && json.Unmarshal(task.BackendState, &details) != nil {
		details = nil
	}
	systemLogs = []string{"state: " + string(task.State)}
	if task.BackendName == "" {
		endpoint := "local"
		if task.BackendRef == "" {
			endpoint = "none"
		}
		return "", append(append(systemLogs, "endpoint: "+endpoint), failureLogs(details)...), ""
	}
	systemLogs = append(systemLogs, "endpoint: "+task.BackendName)
	if task.BackendRef != "" {
		systemLogs = append(systemLogs, "remote task: "+task.BackendRef)
		if ep, ok := a.endpoints(task.BackendName); ok {
			tesURI = ep.TaskURL(task.BackendRef)
		}
	}
	systemLogs = append(systemLogs, failureLogs(details)...)
	if key, _ := details[DetailKey].(string); strings.HasPrefix(key, prefix) && !strings.Contains(key, "..") {
		provenanceKey = key
	} else if reason, _ := details[DetailError].(string); reason != "" {
		systemLogs = append(systemLogs, "provenance not attached: "+reason)
	}
	return tesURI, systemLogs, provenanceKey
}

// failureLogs returns the system log lines that say why a task failed, from
// its backend details: the failure reason fit for the run's owner, and the
// system logs of the endpoint's last attempt as the remote backend stored
// them (the last lines, each cut to 500 characters).
func failureLogs(details map[string]any) []string {
	var logs []string
	if reason, _ := details[backend.DetailFailureReason].(string); reason != "" {
		logs = append(logs, "reason: "+reason)
	}
	lines, _ := details["system_logs"].([]any)
	for _, l := range lines {
		if s, ok := l.(string); ok && s != "" {
			logs = append(logs, "endpoint log: "+s)
		}
	}
	return logs
}
