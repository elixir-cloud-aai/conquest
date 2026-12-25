// Package provenance attaches the provenance record of each remote task,
// and its usage record (usage.go), to its run, so that the run's owner can
// read them (generic-issues#197, #255).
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
// task: its URL at the endpoint, its state, endpoint and records.
package provenance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	// DetailDigest is the SHA-256 (hex) of the record as stored. The task's
	// details live in Conquest's database, which a run's own code can't
	// write, unlike the run's bucket: the digest tells an untouched record.
	DetailDigest = "provenance_sha256"
)

// prefix is where records go, relative to the run's root: below the
// outputs, which the run-files route serves.
const prefix = "outputs/provenance/"

// MaxRecord is the size from which a record counts as too large: the
// remote backend reads no more of a response (4 MiB).
const MaxRecord = 4 << 20

// DefaultTimeout bounds the fetch and the store of a task's records. The
// reconciler waits for it, as it waits for each task's status lookup.
const DefaultTimeout = 10 * time.Second

// Endpoint is a remote TES endpoint; remote.Backend satisfies it.
type Endpoint interface {
	// Provenance returns the body and status of GET
	// <endpoint>/tasks/<id>/provenance; err only without a response.
	Provenance(ctx context.Context, remoteTaskID string) ([]byte, int, error)
	// Usage is as Provenance, of GET <endpoint>/tasks/<id>/usage.
	Usage(ctx context.Context, remoteTaskID string) ([]byte, int, error)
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
	// Off stops fetching provenance (CONQUEST_TASK_PROVENANCE=false);
	// DescribeTask still describes tasks.
	Off bool
	// UsageOff stops fetching usage (CONQUEST_TASK_USAGE=false).
	UsageOff bool
	// Timeout bounds the fetch and the store of a task's records
	// together; zero: DefaultTimeout.
	Timeout time.Duration
}

// Attacher attaches the provenance and usage of remote tasks to their runs.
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
		cfg.Off, cfg.UsageOff = true, true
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

// Off reports whether the Attacher fetches no provenance.
func (a *Attacher) Off() bool { return a.cfg.Off }

// UsageOff reports whether the Attacher fetches no usage.
func (a *Attacher) UsageOff() bool { return a.cfg.UsageOff }

// kind is a kind of record that endpoints have of their tasks.
type kind struct {
	name string // in logs and reasons
	// prefix is where the records go, relative to the run's root
	prefix string
	// detailKey, detailError and detailDigest are the keys of the outcome
	// in a task's backend details
	detailKey, detailError, detailDigest string
	// optional: an endpoint without the record is not worth a note
	optional bool
	read     func(ep Endpoint, ctx context.Context, remoteTaskID string) ([]byte, int, error)
	// valid checks a record beyond being JSON; nil: no check
	valid func(body []byte, remoteTaskID string) bool
}

var provenanceRecord = kind{
	name: "provenance", prefix: prefix, detailKey: DetailKey, detailError: DetailError, detailDigest: DetailDigest,
	read: Endpoint.Provenance,
}

var unsafe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// key returns where a task's record goes, relative to its run's root, e.g.
// outputs/provenance/<task ID>/attempt-<NNN>.json.
func (k kind) key(task *domain.Task) string {
	id := unsafe.ReplaceAllString(task.TaskID, "_")
	if id == "" || id == "." || id == ".." {
		id = "_"
	}
	return fmt.Sprintf("%s%s/attempt-%03d.json", k.prefix, id, task.Attempt)
}

// TaskEnded attaches the records of a remote task that reached a final
// state, and notes each outcome in status.Details (e.g. DetailKey or
// DetailError). It implements reconciler.TaskObserver.
func (a *Attacher) TaskEnded(ctx context.Context, task *domain.Task, status *backend.BackendStatus) {
	kinds := a.kinds()
	if len(kinds) == 0 || task.BackendName == "" || task.BackendRef == "" {
		return
	}
	if status.Details == nil {
		status.Details = map[string]any{}
	}
	// one time limit for all records: the reconciler waits
	ctx, cancel := context.WithTimeout(ctx, a.cfg.Timeout)
	defer cancel()
	ep, run, targetErr := a.target(ctx, task)
	for _, k := range kinds {
		log := a.log.With("task_id", task.TaskID, "run_id", task.RunID, "endpoint", task.BackendName)
		var key, digest string
		err := targetErr
		if err == nil {
			key, digest, err = a.attach(ctx, k, ep, run, task)
		}
		var f *failure
		switch {
		case err == nil:
			status.Details[k.detailKey] = key
			status.Details[k.detailDigest] = digest
			log.Info("task "+k.name+" attached", "key", key, "sha256", digest)
		case k.optional && errors.As(err, &f) && f.notOffered:
			log.Debug("task "+k.name+" not offered", "err", err)
		default:
			// owners see the reason only; the cause (addresses, auth
			// errors) goes to the server log
			status.Details[k.detailError] = reason(err)
			log.Warn("task "+k.name+" not attached", "err", err)
		}
	}
}

// kinds returns the records to attach.
func (a *Attacher) kinds() []kind {
	var kinds []kind
	if !a.cfg.Off {
		kinds = append(kinds, provenanceRecord)
	}
	if !a.cfg.UsageOff {
		kinds = append(kinds, usageRecord)
	}
	return kinds
}

// failure is an error with a reason fit for the run's owner.
type failure struct {
	reason string
	cause  error
	// notOffered: the endpoint answered that it has no such record
	notOffered bool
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

// target returns the endpoint and the run of a task, or why its records
// have nowhere to come from or to go: no request to the endpoint then.
func (a *Attacher) target(ctx context.Context, task *domain.Task) (Endpoint, *domain.Run, error) {
	ep, ok := a.endpoints(task.BackendName)
	if !ok {
		return nil, nil, &failure{reason: fmt.Sprintf("endpoint %s is not configured", task.BackendName)}
	}
	run, err := a.runs.Run(ctx, task.RunID)
	if err != nil {
		return nil, nil, &failure{reason: "run storage unavailable", cause: err}
	}
	if run == nil {
		return nil, nil, &failure{reason: "run not found"}
	}
	if run.DataDeletedAt != nil {
		// never recreate objects of a run whose data retention deleted
		return nil, nil, &failure{reason: "run data deleted"}
	}
	return ep, run, nil
}

// attach fetches one record and stores it; it returns the record's key,
// relative to the run's root, and the SHA-256 (hex) of what it stored.
func (a *Attacher) attach(ctx context.Context, k kind, ep Endpoint, run *domain.Run, task *domain.Task) (string, string, error) {
	body, err := a.fetch(ctx, k, ep, task.BackendRef)
	if err != nil {
		return "", "", err
	}
	bucket, client, err := a.objects.Client(ctx, run.RunID)
	if err != nil {
		return "", "", &failure{reason: "run storage unavailable", cause: err}
	}
	key := k.key(task)
	full := a.runs.LayoutOf(run).RunRoot(run.RunID) + key
	if err := client.Put(ctx, bucket, full, bytes.NewReader(body), int64(len(body))); err != nil {
		return "", "", &failure{reason: "run storage unavailable", cause: err}
	}
	sum := sha256.Sum256(body)
	return key, hex.EncodeToString(sum[:]), nil
}

// fetch reads the record, with one retry after a failure that may pass
// (no response, 429, 5xx except 501).
func (a *Attacher) fetch(ctx context.Context, k kind, ep Endpoint, id string) ([]byte, error) {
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
		body, status, err = k.read(ep, ctx, id)
		body, transient, err = k.outcome(id, body, status, err)
		if err == nil {
			return body, nil
		}
		if !transient {
			return nil, err
		}
	}
	return nil, err
}

// outcome maps one answer for a remote task to the record or an error, and
// whether a retry may help.
func (k kind) outcome(id string, body []byte, status int, err error) ([]byte, bool, error) {
	switch {
	case err != nil:
		return nil, true, &failure{reason: "endpoint unreachable", cause: err}
	case status == http.StatusOK:
		if len(body) >= MaxRecord {
			// the remote backend reads at most this much: likely cut off
			return nil, false, &failure{reason: "endpoint's " + k.name + " is too large"}
		}
		if !json.Valid(body) {
			return nil, false, &failure{reason: "endpoint's " + k.name + " is not JSON"}
		}
		if k.valid != nil && !k.valid(body, id) {
			return nil, false, &failure{reason: "endpoint's " + k.name + " is not a record of the task"}
		}
		return body, false, nil
	case status == http.StatusNotFound || status == http.StatusNotImplemented ||
		status == http.StatusMethodNotAllowed:
		return nil, false, &failure{reason: fmt.Sprintf("endpoint has no %s for the task (HTTP %d)", k.name, status), notOffered: true}
	case status == http.StatusTooManyRequests || status >= 500:
		return nil, true, &failure{reason: fmt.Sprintf("endpoint failed to give the %s (HTTP %d)", k.name, status)}
	default:
		return nil, false, &failure{reason: fmt.Sprintf("endpoint refused the %s request (HTTP %d)", k.name, status)}
	}
}

// DescribeTask returns the WES task log fields of a task: the remote
// task's URL at its endpoint ("" for local tasks and unknown endpoints),
// system log lines with its state, endpoint ("none" while no backend has
// taken it), remote task ID, why it failed, the endpoint's system log
// lines and why a record was not attached, and the keys of the attached
// provenance and usage records relative to the run's root ("" if none).
func (a *Attacher) DescribeTask(task *domain.Task) (tesURI string, systemLogs []string, provenanceKey, usageKey string) {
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
		return "", append(append(systemLogs, "endpoint: "+endpoint), failureLogs(details)...), "", ""
	}
	systemLogs = append(systemLogs, "endpoint: "+task.BackendName)
	if task.BackendRef != "" {
		systemLogs = append(systemLogs, "remote task: "+task.BackendRef)
		if ep, ok := a.endpoints(task.BackendName); ok {
			tesURI = ep.TaskURL(task.BackendRef)
		}
	}
	systemLogs = append(systemLogs, failureLogs(details)...)
	provenanceKey, note := provenanceRecord.stored(details)
	systemLogs = append(systemLogs, note...)
	usageKey, note = usageRecord.stored(details)
	systemLogs = append(systemLogs, note...)
	return tesURI, systemLogs, provenanceKey, usageKey
}

// RecordDigests returns the SHA-256 (hex) of the task's stored provenance
// and usage records, from its backend details ("" where no record was
// stored or the digest is malformed).
func (a *Attacher) RecordDigests(task *domain.Task) (provenanceDigest, usageDigest string) {
	var details map[string]any
	if len(task.BackendState) == 0 || json.Unmarshal(task.BackendState, &details) != nil {
		return "", ""
	}
	return provenanceRecord.digest(details), usageRecord.digest(details)
}

// digest returns a stored record's digest from its task's backend details:
// only with the record's key, and only as 64 lowercase hex digits.
func (k kind) digest(details map[string]any) string {
	if key, _ := k.stored(details); key == "" {
		return ""
	}
	d, _ := details[k.detailDigest].(string)
	if len(d) != sha256.Size*2 || strings.Trim(d, "0123456789abcdef") != "" {
		return ""
	}
	return d
}

// stored returns a record's key from its task's backend details, or the
// system log line that says why there is none.
func (k kind) stored(details map[string]any) (string, []string) {
	if key, _ := details[k.detailKey].(string); strings.HasPrefix(key, k.prefix) && !strings.Contains(key, "..") {
		return key, nil
	}
	if reason, _ := details[k.detailError].(string); reason != "" {
		return "", []string{k.name + " not attached: " + reason}
	}
	return "", nil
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
