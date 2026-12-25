package routing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/backend/remote"
	"github.com/anuragxxd/conquest/internal/domain"
)

type fakeBackend struct {
	name      string
	submitErr error
	submitted []string
	refreshed []string
	cancelled []string
	owners    []string            // run owner in each Submit's context
	runTags   []map[string]string // run tags in each Submit's context
	attempts  []int64             // the task's capability attempt in each Submit
}

func (f *fakeBackend) Submit(ctx context.Context, task *domain.Task) error {
	f.submitted = append(f.submitted, task.TaskID)
	f.owners = append(f.owners, remote.RunOwnerFromContext(ctx))
	f.runTags = append(f.runTags, remote.RunTagsFromContext(ctx))
	f.attempts = append(f.attempts, task.CapAttempt)
	if f.submitErr != nil {
		return f.submitErr
	}
	task.BackendRef = f.name + "-ref"
	return nil
}

func (f *fakeBackend) Refresh(_ context.Context, task *domain.Task) (*backend.BackendStatus, error) {
	f.refreshed = append(f.refreshed, task.TaskID)
	return &backend.BackendStatus{Phase: domain.StateRunning, Reason: f.name}, nil
}

func (f *fakeBackend) Cancel(_ context.Context, task *domain.Task) error {
	f.cancelled = append(f.cancelled, task.TaskID)
	return nil
}

type fakeRuns map[string]*domain.Run

func (f fakeRuns) Get(_ context.Context, id string) (*domain.Run, error) {
	if r, ok := f[id]; ok {
		return r, nil
	}
	return nil, errors.New("not found")
}

func setup(t *testing.T, runTags map[string]string) (*Backend, *fakeBackend, *fakeBackend, *fakeBackend) {
	t.Helper()
	cfg := testConfig(func(c *Config) {
		c.Routing.Rules = []Rule{{Name: "qc", Match: Match{Engines: []string{"nextflow"}}, Backends: []string{"tesk-b", "funnel-a"}}}
	})
	local, funnel, tesk := &fakeBackend{name: "local"}, &fakeBackend{name: "funnel-a"}, &fakeBackend{name: "tesk-b"}
	payload, _ := json.Marshal(map[string]any{"tags": runTags})
	runs := fakeRuns{"r1": {RunID: "r1", WorkflowEngine: "nextflow", RequestPayload: payload}}
	b := newBackend(cfg, local, map[string]backend.TaskBackend{"funnel-a": funnel, "tesk-b": tesk}, runs, "conquest",
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	return b, local, funnel, tesk
}

// The run's bucket comes from its stored run root.
func TestRunInfoTakesTheBucketFromTheRunRoot(t *testing.T) {
	b, _, _, _ := setup(t, nil)
	b.runs = fakeRuns{
		"own":    {RunID: "own", RunRootURI: "s3://run-own/v1/workflow-runs/own/"},
		"broken": {RunID: "broken", RunRootURI: "v1/workflow-runs/broken/"},
		"stub":   {RunID: "stub"},
	}
	for runID, want := range map[string]runInfo{
		"own":     {Bucket: "run-own"},
		"broken":  {NoBucket: "run root names no bucket"},
		"stub":    {},
		"missing": {NoBucket: "run's bucket unknown: run lookup failed"},
	} {
		got := b.runInfo(context.Background(), runID)
		if got.Bucket != want.Bucket || got.NoBucket != want.NoBucket {
			t.Errorf("runInfo(%s) = %+v, want bucket %q, no bucket %q", runID, got, want.Bucket, want.NoBucket)
		}
	}
}

// Tasks of a run whose run root names no bucket stay local.
func TestBadRunRootStaysLocal(t *testing.T) {
	b, local, _, _ := setup(t, map[string]string{DataClassTag: "public"})
	b.runs = fakeRuns{"r1": {RunID: "r1", WorkflowEngine: "nextflow", RunRootURI: "v1/workflow-runs/r1/"}}
	task := taskWith(nfTask)
	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if rec := record(t, task); len(local.submitted) != 1 || !strings.Contains(rec.LocalOnly, "run root") {
		t.Fatalf("record = %+v, local submissions %d", rec, len(local.submitted))
	}
}

// Tasks of a run that can't be read stay local.
func TestUnreadableRunStaysLocal(t *testing.T) {
	b, local, _, _ := setup(t, map[string]string{DataClassTag: "public"})
	task := taskWith(nfTask)
	task.RunID = "missing"
	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if rec := record(t, task); len(local.submitted) != 1 || !strings.Contains(rec.LocalOnly, "lookup failed") {
		t.Fatalf("record = %+v, local submissions %d", rec, len(local.submitted))
	}
}

func record(t *testing.T, task *domain.Task) Record {
	t.Helper()
	var rec Record
	if err := json.Unmarshal(task.Route, &rec); err != nil {
		t.Fatalf("route: %v (%s)", err, task.Route)
	}
	return rec
}

func TestSubmitGoesToFirstCandidate(t *testing.T) {
	b, local, _, tesk := setup(t, map[string]string{DataClassTag: "public"})
	task := taskWith(nfTask)

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}

	if task.BackendName != "tesk-b" || task.BackendRef != "tesk-b-ref" || len(tesk.submitted) != 1 || len(local.submitted) != 0 {
		t.Fatalf("task = %+v", task)
	}
	rec := record(t, task)
	if rec.Chosen != "tesk-b" || rec.Rule != "qc" || len(rec.Attempts) != 1 || rec.Attempts[0].Outcome != "accepted" {
		t.Errorf("record = %+v", rec)
	}
}

func TestSubmitFallsBackAfterCertainRefusal(t *testing.T) {
	b, local, funnel, tesk := setup(t, map[string]string{DataClassTag: "public"})
	tesk.submitErr = &remote.SubmitError{Endpoint: "tesk-b", Refused: true, Err: errors.New("HTTP 503")}
	funnel.submitErr = &remote.SubmitError{Endpoint: "funnel-a", Refused: true, Err: errors.New("connection refused")}
	task := taskWith(nfTask)

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}

	if task.BackendName != "" || task.BackendRef != "local-ref" || len(local.submitted) != 1 {
		t.Fatalf("task = %+v", task)
	}
	rec := record(t, task)
	var outcomes []string
	for _, a := range rec.Attempts {
		outcomes = append(outcomes, a.Backend+":"+a.Outcome)
	}
	if !slices.Equal(outcomes, []string{"tesk-b:refused", "funnel-a:refused", "local:accepted"}) || rec.Chosen != Local {
		t.Errorf("attempts = %v, chosen = %q", outcomes, rec.Chosen)
	}
}

func TestSubmitStopsWhenOutcomeIsUnknown(t *testing.T) {
	b, local, funnel, tesk := setup(t, map[string]string{DataClassTag: "public"})
	tesk.submitErr = &remote.SubmitError{Endpoint: "tesk-b", Refused: false, Err: errors.New("HTTP 502")}
	task := taskWith(nfTask)

	err := b.Submit(context.Background(), task)

	if err == nil || len(funnel.submitted) != 0 || len(local.submitted) != 0 {
		t.Fatalf("err = %v; a task that may exist on tesk-b was offered elsewhere", err)
	}
	if task.BackendName != "tesk-b" {
		t.Errorf("BackendName = %q, want tesk-b for the audit trail", task.BackendName)
	}
	if rec := record(t, task); rec.Attempts[0].Outcome != "unknown" || rec.Chosen != "" {
		t.Errorf("record = %+v", rec)
	}
}

func TestRunWithDisallowedDataClassStaysLocal(t *testing.T) {
	b, local, funnel, tesk := setup(t, map[string]string{DataClassTag: "patient"})
	task := taskWith(nfTask)

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}

	if len(local.submitted) != 1 || len(funnel.submitted)+len(tesk.submitted) != 0 {
		t.Fatalf("local=%v funnel=%v tesk=%v", local.submitted, funnel.submitted, tesk.submitted)
	}
	if rec := record(t, task); len(rec.Excluded) != 2 {
		t.Errorf("exclusions = %v", rec.Excluded)
	}
}

func TestUnknownRunRoutesWithoutRunDetails(t *testing.T) {
	b, local, _, _ := setup(t, nil)
	task := taskWith(nfTask)
	task.RunID = "missing"

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}

	// no engine, so the nextflow rule doesn't match
	if len(local.submitted) != 1 {
		t.Fatalf("local submissions = %d", len(local.submitted))
	}
}

// Submit passes the run's owner to the backend, for endpoints that name it
// (remote on_behalf_of_header); runs without an owner pass none.
func TestSubmitPassesTheRunOwner(t *testing.T) {
	for _, owner := range []string{"https://idp/|alice", ""} {
		b, _, _, tesk := setup(t, map[string]string{DataClassTag: "public"})
		b.runs.(fakeRuns)["r1"].Owner = owner

		if err := b.Submit(context.Background(), taskWith(nfTask)); err != nil {
			t.Fatalf("submit: %v", err)
		}

		if len(tesk.owners) != 1 || tesk.owners[0] != owner {
			t.Errorf("owner %q: backend saw %q", owner, tesk.owners)
		}
	}
}

// End to end through a real remote backend: after the first candidate
// refuses, the endpoint that takes the task gets the run owner's subject
// in its on_behalf_of_header on POST /tasks.
func TestSubmitNamesTheRunOwnerToARemoteEndpoint(t *testing.T) {
	var got []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Clone())
		_, _ = io.WriteString(w, `{"id":"remote-1"}`)
	}))
	t.Cleanup(srv.Close)
	ep := remote.EndpointConfig{Name: "funnel-a", URL: srv.URL + "/v1", OnBehalfOfHeader: "X-On-Behalf-Of", OnBehalfOfIssuer: "https://idp/"}
	if err := ep.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	b, _, _, tesk := setup(t, map[string]string{DataClassTag: "public"})
	tesk.submitErr = &remote.SubmitError{Endpoint: "tesk-b", Refused: true, Err: errors.New("HTTP 503")}
	b.remotes["funnel-a"] = remote.New(ep, "conquest-test", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.runs.(fakeRuns)["r1"].Owner = "https://idp/|alice"
	task := taskWith(nfTask)

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}

	if task.BackendName != "funnel-a" || len(got) != 1 {
		t.Fatalf("task = %+v, requests = %d", task, len(got))
	}
	if v := got[0].Get("X-On-Behalf-Of"); v != "alice" {
		t.Errorf("X-On-Behalf-Of = %q, want alice", v)
	}
}

func TestSubmitPassesTheRunTags(t *testing.T) {
	runTags := map[string]string{DataClassTag: "public", "gateway.pipeline": "locality"}
	b, _, _, tesk := setup(t, runTags)

	if err := b.Submit(context.Background(), taskWith(nfTask)); err != nil {
		t.Fatalf("submit: %v", err)
	}

	if len(tesk.runTags) != 1 || !maps.Equal(tesk.runTags[0], runTags) {
		t.Errorf("backend saw run tags %v, want %v", tesk.runTags, runTags)
	}
}

// End to end from a federation config file through a real remote backend:
// the endpoint gets the run tags that match its forward_run_tags, and run
// tags overwrite neither its own tags nor conquest_task_id.
func TestSubmitForwardsAllowListedRunTagsToARemoteEndpoint(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body)
		_, _ = io.WriteString(w, `{"id":"remote-1"}`)
	}))
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "federation.yaml")
	config := `
endpoints:
  - name: gateway
    url: ` + srv.URL + `/ga4gh/tes/v1
    tags: {gateway.backends: tesk}
    forward_run_tags: ["gateway.*"]
    data_classes: [unclassified]
routing:
  rules:
    - name: all
      match: {}
      backends: [gateway]
`
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(file)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	payload, _ := json.Marshal(map[string]any{"tags": map[string]string{
		"gateway.pipeline":     "locality",
		"gateway.backends":     "forged",
		"conquest_task_id":     "forged",
		"conquest.tes_backend": "gateway",
		"project":              "not forwarded",
	}})
	runs := fakeRuns{"r1": {RunID: "r1", WorkflowEngine: "nextflow", RequestPayload: payload}}
	b, err := New(cfg, &fakeBackend{name: "local"}, runs, "conquest", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	task := taskWith(nfTask)

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}

	if task.BackendName != "gateway" || len(got) != 1 {
		t.Fatalf("task = %+v, requests = %d", task, len(got))
	}
	want := map[string]any{"gateway.pipeline": "locality", "gateway.backends": "tesk", remote.TaskIDTag: "t1"}
	if tags, _ := got[0]["tags"].(map[string]any); !maps.Equal(tags, want) {
		t.Errorf("tags = %v, want %v", tags, want)
	}
}

func TestRefreshAndCancelGoToTheTasksBackend(t *testing.T) {
	b, local, funnel, _ := setup(t, nil)
	remoteTask := &domain.Task{TaskID: "t1", BackendName: "funnel-a", BackendRef: "x"}
	localTask := &domain.Task{TaskID: "t2", BackendRef: "job"}

	_, _ = b.Refresh(context.Background(), remoteTask)
	_ = b.Cancel(context.Background(), remoteTask)
	_, _ = b.Refresh(context.Background(), localTask)
	_ = b.Cancel(context.Background(), localTask)

	if !slices.Equal(funnel.refreshed, []string{"t1"}) || !slices.Equal(funnel.cancelled, []string{"t1"}) ||
		!slices.Equal(local.refreshed, []string{"t2"}) || !slices.Equal(local.cancelled, []string{"t2"}) {
		t.Errorf("funnel=%v/%v local=%v/%v", funnel.refreshed, funnel.cancelled, local.refreshed, local.cancelled)
	}
}

func TestTaskOnRemovedEndpointIsSystemError(t *testing.T) {
	b, _, _, _ := setup(t, nil)
	task := &domain.Task{TaskID: "t1", BackendName: "gone", BackendRef: "x"}

	st, err := b.Refresh(context.Background(), task)

	if err != nil || st.Phase != domain.StateSystemError {
		t.Fatalf("status = %+v, err = %v", st, err)
	}
	if err := b.Cancel(context.Background(), task); err != nil {
		t.Errorf("cancel: %v", err)
	}
}

func TestAllCandidatesRefusingIsRetryable(t *testing.T) {
	b, local, funnel, tesk := setup(t, map[string]string{DataClassTag: "public"})
	refused := func(name string) error {
		return &remote.SubmitError{Endpoint: name, Refused: true, Err: errors.New("HTTP 503")}
	}
	tesk.submitErr, funnel.submitErr = refused("tesk-b"), refused("funnel-a")
	local.submitErr = backend.Retryable(errors.New("etcdserver: request timed out"))
	task := taskWith(nfTask)

	err := b.Submit(context.Background(), task)

	if !backend.IsRetryable(err) {
		t.Fatalf("err = %v, want retryable: nothing was created", err)
	}
	if rec := record(t, task); rec.Attempts[len(rec.Attempts)-1].Outcome != "failed" {
		t.Errorf("record = %+v", rec)
	}
}

func TestUnknownOutcomeIsNotRetryable(t *testing.T) {
	b, _, _, tesk := setup(t, map[string]string{DataClassTag: "public"})
	tesk.submitErr = &remote.SubmitError{Endpoint: "tesk-b", Refused: false, Err: errors.New("HTTP 502")}

	if err := b.Submit(context.Background(), taskWith(nfTask)); backend.IsRetryable(err) {
		t.Fatalf("err = %v: a task that may exist on tesk-b must not be submitted again", err)
	}
}

func TestRemoteNamesOnlyRemoteEndpoints(t *testing.T) {
	ep := remote.New(remote.EndpointConfig{Name: "gw", URL: "https://tes.example.org/ga4gh/tes/v1"}, "c", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	b := newBackend(&Config{}, &fakeBackend{name: "local"}, map[string]backend.TaskBackend{"gw": ep, "stub": &fakeBackend{name: "stub"}},
		nil, "conquest", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if got, ok := b.Remote("gw"); !ok || got != ep {
		t.Errorf("Remote(gw) = %v, %v", got, ok)
	}
	for _, name := range []string{"", "local", "stub", "unknown"} {
		if _, ok := b.Remote(name); ok {
			t.Errorf("Remote(%q) found", name)
		}
	}
}
