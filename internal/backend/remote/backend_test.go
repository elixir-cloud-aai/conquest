package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/domain"
)

// fakeTES is a minimal TES server that records requests.
type fakeTES struct {
	mu        sync.Mutex
	created   []map[string]any
	headers   []http.Header
	createRes func() (int, string)
	state     string
	exitCode  int
	sysLogs   []string
	cancelled []string
	getStatus int
	// fullLogs, if set, is the FULL view's logs instead of one attempt
	// with exitCode and sysLogs
	fullLogs []any
	// views lists the views asked for
	views []string
}

func (f *fakeTES) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headers = append(f.headers, r.Header.Clone())
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/ga4gh/tes/v1/tasks":
		var body map[string]any
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &body)
		f.created = append(f.created, body)
		status, resp := http.StatusOK, `{"id":"remote-1"}`
		if f.createRes != nil {
			status, resp = f.createRes()
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":cancel"):
		f.cancelled = append(f.cancelled, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/ga4gh/tes/v1/tasks/"), ":cancel"))
		_, _ = io.WriteString(w, `{}`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/ga4gh/tes/v1/tasks/"):
		if f.getStatus != 0 {
			w.WriteHeader(f.getStatus)
			return
		}
		task := map[string]any{"id": "remote-1", "state": f.state}
		f.views = append(f.views, r.URL.Query().Get("view"))
		if r.URL.Query().Get("view") == "BASIC" {
			task["logs"] = []any{map[string]any{"logs": []any{map[string]any{"exit_code": f.exitCode}}}}
		}
		if r.URL.Query().Get("view") == "FULL" && f.fullLogs != nil {
			task["logs"] = f.fullLogs
		} else if r.URL.Query().Get("view") == "FULL" {
			task["logs"] = []any{map[string]any{
				"logs":        []any{map[string]any{"exit_code": f.exitCode}},
				"system_logs": f.sysLogs,
			}}
		}
		_ = json.NewEncoder(w).Encode(task)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newTestBackend(t *testing.T, fake *fakeTES, mutate func(*EndpointConfig)) (*Backend, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg := EndpointConfig{Name: "tes-a", URL: srv.URL + "/ga4gh/tes/v1/"}
	if mutate != nil {
		mutate(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return New(cfg, "conquest-test", nil, slog.New(slog.NewTextHandler(io.Discard, nil))), srv
}

const storedTask = `{
	"id": "local-id", "state": "QUEUED", "creation_time": "2026-01-01T00:00:00Z",
	"name": "sayHello (1)",
	"executors": [{"image": "busybox", "command": ["true"], "workdir": "/work"}],
	"inputs": [
		{"url": "s3://conquest/v1/workflow-runs/r1/work/.command.sh", "path": "/work/.command.sh"},
		{"url": "https://example.org/ref.fa", "path": "/work/ref.fa"},
		{"content": "x", "path": "/work/inline"}
	],
	"outputs": [{"url": "s3://conquest/v1/workflow-runs/r1/work/out%20file.txt", "path": "/work/out file.txt"}],
	"resources": {"cpu_cores": 2, "backend_parameters": {"k": "v"}},
	"tags": {"conquest_run_id": "r1", "conquest.tes_backend": "tes-a", "user": "kept"},
	"unmodelled_field": {"kept": true}
}`

func newTask() *domain.Task {
	return &domain.Task{TaskID: "t1", RunID: "r1", State: domain.StateQueued, TaskRequestPayload: json.RawMessage(storedTask)}
}

func TestSubmitTranslatesTheTask(t *testing.T) {
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, func(c *EndpointConfig) {
		c.S3URLStyle = S3StyleEndpoint
		c.S3Host = "s3.example.org:9000"
		c.Tags = map[string]string{"gateway.backends": `{"type":"allow"}`}
		c.Headers = map[string]string{"X-On-Behalf-Of": "alice"}
	})
	task := newTask()

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}

	if task.BackendRef != "remote-1" {
		t.Fatalf("BackendRef = %q, want remote-1", task.BackendRef)
	}
	got := fake.created[0]
	for _, f := range []string{"id", "state", "creation_time"} {
		if _, ok := got[f]; ok {
			t.Errorf("server field %q was sent", f)
		}
	}
	if got["unmodelled_field"] == nil {
		t.Error("fields Conquest doesn't model must be kept")
	}
	wantTags := map[string]any{"user": "kept", "gateway.backends": `{"type":"allow"}`, TaskIDTag: "t1"}
	if tags, _ := json.Marshal(got["tags"]); string(tags) != mustJSON(wantTags) {
		t.Errorf("tags = %s, want %s", tags, mustJSON(wantTags))
	}
	inputs := got["inputs"].([]any)
	if u := inputs[0].(map[string]any)["url"]; u != "s3://s3.example.org:9000/conquest/v1/workflow-runs/r1/work/.command.sh" {
		t.Errorf("s3 input url = %v", u)
	}
	if u := inputs[1].(map[string]any)["url"]; u != "https://example.org/ref.fa" {
		t.Errorf("https input url changed: %v", u)
	}
	if u := got["outputs"].([]any)[0].(map[string]any)["url"]; u != "s3://s3.example.org:9000/conquest/v1/workflow-runs/r1/work/out%20file.txt" {
		t.Errorf("output url = %v", u)
	}
	h := fake.headers[0]
	if h.Get("Via") != "1.1 conquest-test" || h.Get("X-On-Behalf-Of") != "alice" {
		t.Errorf("headers = %v", h)
	}
}

func TestSubmitBucketStyleKeepsS3URLs(t *testing.T) {
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, nil)

	if err := b.Submit(context.Background(), newTask()); err != nil {
		t.Fatalf("submit: %v", err)
	}

	in := fake.created[0]["inputs"].([]any)[0].(map[string]any)["url"]
	if in != "s3://conquest/v1/workflow-runs/r1/work/.command.sh" {
		t.Errorf("url = %v", in)
	}
}

func TestSubmitClassifiesFailures(t *testing.T) {
	for _, tc := range []struct {
		status  int
		refused bool
	}{
		{http.StatusBadRequest, true},
		{http.StatusUnauthorized, true},
		{http.StatusServiceUnavailable, true},
		{http.StatusRequestTimeout, false},
		{http.StatusInternalServerError, false},
		{http.StatusBadGateway, false},
		{http.StatusGatewayTimeout, false},
	} {
		fake := &fakeTES{createRes: func() (int, string) { return tc.status, `{"msg":"no"}` }}
		b, _ := newTestBackend(t, fake, nil)

		err := b.Submit(context.Background(), newTask())

		var se *SubmitError
		if !errors.As(err, &se) || se.Refused != tc.refused {
			t.Errorf("HTTP %d: err = %v, want refused=%v", tc.status, err, tc.refused)
		}
		// owners read the endpoint, the outcome and the status, never the body
		outcome := "outcome unknown"
		if tc.refused {
			outcome = "refused"
		}
		if want := fmt.Sprintf("endpoint tes-a %s: HTTP %d", outcome, tc.status); backend.OwnerReason(err) != want {
			t.Errorf("HTTP %d: owner reason = %q, want %q", tc.status, backend.OwnerReason(err), want)
		}
	}
}

func TestSubmitWithoutTaskIDIsUnknownOutcome(t *testing.T) {
	fake := &fakeTES{createRes: func() (int, string) { return http.StatusOK, `{}` }}
	b, _ := newTestBackend(t, fake, nil)

	err := b.Submit(context.Background(), newTask())

	var se *SubmitError
	if !errors.As(err, &se) || se.Refused {
		t.Fatalf("err = %v, want unknown outcome", err)
	}
	if got, want := backend.OwnerReason(err), "endpoint tes-a outcome unknown: HTTP 200 without a task ID"; got != want {
		t.Fatalf("owner reason = %q, want %q", got, want)
	}
}

func TestSubmitToUnreachableEndpointIsRefused(t *testing.T) {
	b, srv := newTestBackend(t, &fakeTES{}, nil)
	srv.Close()

	err := b.Submit(context.Background(), newTask())

	var se *SubmitError
	if !errors.As(err, &se) || !se.Refused {
		t.Fatalf("err = %v, want refused", err)
	}
	// the dial error names the endpoint's address: never the owner's to read
	if got, want := backend.OwnerReason(err), "endpoint tes-a not reached"; got != want {
		t.Fatalf("owner reason = %q, want %q", got, want)
	}
}

func TestSubmitWithoutCredentialsIsRefusedAndSendsNothing(t *testing.T) {
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, func(c *EndpointConfig) {
		c.Auth = AuthConfig{Type: AuthBearer, TokenEnv: "CONQUEST_TEST_UNSET_TOKEN"}
	})

	err := b.Submit(context.Background(), newTask())

	var se *SubmitError
	if !errors.As(err, &se) || !se.Refused || len(fake.created) != 0 {
		t.Fatalf("err = %v, requests = %d; want refused before sending", err, len(fake.created))
	}
}

func TestRefreshMapsStates(t *testing.T) {
	for remoteState, want := range map[string]domain.State{
		"QUEUED":         domain.StateInitializing,
		"INITIALIZING":   domain.StateInitializing,
		"RUNNING":        domain.StateRunning,
		"PAUSED":         domain.StateRunning,
		"EXECUTOR_ERROR": domain.StateExecutorError,
		"SYSTEM_ERROR":   domain.StateSystemError,
		"CANCELED":       domain.StateCanceled,
		"PREEMPTED":      domain.StateSystemError,
		"CANCELING":      domain.StateRunning, // kept
		"UNKNOWN":        domain.StateRunning, // kept
	} {
		b, _ := newTestBackend(t, &fakeTES{state: remoteState}, nil)
		task := newTask()
		task.State, task.BackendRef = domain.StateRunning, "remote-1"

		st, err := b.Refresh(context.Background(), task)

		if err != nil || st.Phase != want {
			t.Errorf("remote %s: phase = %v, err = %v; want %s", remoteState, st, err, want)
		}
	}
}

func TestRefreshCompleteReadsExitCodeAndLogs(t *testing.T) {
	b, _ := newTestBackend(t, &fakeTES{state: "COMPLETE", exitCode: 0, sysLogs: []string{"upload finished"}}, nil)
	task := newTask()
	task.State, task.BackendRef = domain.StateRunning, "remote-1"

	st, err := b.Refresh(context.Background(), task)

	if err != nil || st.Phase != domain.StateComplete || st.ExitCode == nil || *st.ExitCode != 0 {
		t.Fatalf("status = %+v, err = %v", st, err)
	}
	if st.Details["endpoint"] != "tes-a" || st.Details["remote_task_id"] != "remote-1" {
		t.Errorf("details = %v", st.Details)
	}
	if logs, _ := st.Details["system_logs"].([]string); len(logs) != 1 {
		t.Errorf("system logs = %v", st.Details["system_logs"])
	}
}

// A task that ended gives its executors' stdout and stderr of the last
// attempt, in executor order; one that runs gives none.
func TestRefreshOfEndedTaskGivesExecutorLogs(t *testing.T) {
	fake := &fakeTES{state: "EXECUTOR_ERROR", fullLogs: []any{
		map[string]any{"logs": []any{map[string]any{"exit_code": 1, "stdout": "old"}}},
		map[string]any{"logs": []any{
			map[string]any{"exit_code": 0, "stdout": "out 0\n"},
			map[string]any{"exit_code": 2, "stdout": "out 1\n", "stderr": "err 1\n"},
		}},
	}}
	b, _ := newTestBackend(t, fake, nil)
	task := newTask()
	task.State, task.BackendRef = domain.StateRunning, "remote-1"

	st, err := b.Refresh(context.Background(), task)

	if err != nil || st.Phase != domain.StateExecutorError || st.ExitCode == nil || *st.ExitCode != 2 {
		t.Fatalf("status = %+v, err = %v", st, err)
	}
	want := []backend.ExecutorLog{{Stdout: "out 0\n"}, {Stdout: "out 1\n", Stderr: "err 1\n"}}
	if !reflect.DeepEqual(st.ExecutorLogs, want) {
		t.Errorf("executor logs = %+v, want %+v", st.ExecutorLogs, want)
	}
	if _, ok := st.Details["executor_logs"]; ok {
		t.Error("executor output must not go into the stored details")
	}

	fake.state = "RUNNING"
	if st, err := b.Refresh(context.Background(), task); err != nil || st.ExecutorLogs != nil {
		t.Errorf("running task: executor logs = %+v, err = %v; want none", st.ExecutorLogs, err)
	}
}

// A FULL view too large to read (e.g. long executor output) doesn't fail
// the task: state and exit code come from the BASIC view, without output.
func TestRefreshOfEndedTaskWithOutputTooLargeUsesBasicView(t *testing.T) {
	huge := strings.Repeat("x", maxBody)
	fake := &fakeTES{state: "COMPLETE", exitCode: 3, fullLogs: []any{
		map[string]any{"logs": []any{map[string]any{"exit_code": 3, "stdout": huge}}},
	}}
	b, _ := newTestBackend(t, fake, nil)
	task := newTask()
	task.State, task.BackendRef = domain.StateRunning, "remote-1"

	st, err := b.Refresh(context.Background(), task)

	if err != nil || st.Phase != domain.StateComplete || st.ExitCode == nil || *st.ExitCode != 3 {
		t.Fatalf("status = %+v, err = %v", st, err)
	}
	if st.ExecutorLogs != nil || st.ExecutorLogsError != "endpoint's task too large to read" {
		t.Errorf("executor logs = %d entries, error %q; want none and why", len(st.ExecutorLogs), st.ExecutorLogsError)
	}
	if got := strings.Join(fake.views, ","); got != "MINIMAL,FULL,BASIC" {
		t.Errorf("views %s, want MINIMAL,FULL,BASIC", got)
	}
}

func TestRefreshOfMissingTaskIsSystemError(t *testing.T) {
	b, _ := newTestBackend(t, &fakeTES{getStatus: http.StatusNotFound}, nil)
	task := newTask()
	task.State, task.BackendRef = domain.StateRunning, "remote-1"

	st, err := b.Refresh(context.Background(), task)

	if err != nil || st.Phase != domain.StateSystemError {
		t.Fatalf("status = %+v, err = %v", st, err)
	}
	if st.FailureReason != "task not found on endpoint tes-a" {
		t.Fatalf("failure reason = %q", st.FailureReason)
	}
}

func TestRefreshGivesUpAfterStaleAfter(t *testing.T) {
	b, srv := newTestBackend(t, &fakeTES{}, func(c *EndpointConfig) { c.StaleAfter.Duration = time.Minute })
	srv.Close()
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b.now = func() time.Time { return clock }
	task := newTask()
	task.State, task.BackendRef = domain.StateRunning, "remote-1"

	if _, err := b.Refresh(context.Background(), task); err == nil {
		t.Fatal("first failure: want an error, so the state is kept")
	}
	clock = clock.Add(59 * time.Second)
	if _, err := b.Refresh(context.Background(), task); err == nil {
		t.Fatal("before StaleAfter: want an error")
	}
	clock = clock.Add(2 * time.Second)
	st, err := b.Refresh(context.Background(), task)
	if err != nil || st.Phase != domain.StateSystemError {
		t.Fatalf("after StaleAfter: status = %+v, err = %v", st, err)
	}
	// the lookup error names the endpoint's address: never the owner's to read
	if st.FailureReason != "endpoint tes-a unreachable for 1m0s" {
		t.Fatalf("failure reason = %q", st.FailureReason)
	}
}

func TestCancel(t *testing.T) {
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, nil)
	task := newTask()
	task.BackendRef = "remote-1"

	if err := b.Cancel(context.Background(), task); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if len(fake.cancelled) != 1 || fake.cancelled[0] != "remote-1" {
		t.Errorf("cancelled = %v", fake.cancelled)
	}
	task.BackendRef = ""
	if err := b.Cancel(context.Background(), task); err != nil || len(fake.cancelled) != 1 {
		t.Errorf("cancel without remote id: err = %v, calls = %d", err, len(fake.cancelled))
	}
}

func TestClientCredentialsTokenIsCached(t *testing.T) {
	var tokenCalls int
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenCalls++
		user, pass, _ := r.BasicAuth()
		if r.FormValue("grant_type") != "client_credentials" || user != "conquest" || pass != "s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"tok","expires_in":3600}`)
	}))
	t.Cleanup(idp.Close)
	t.Setenv("CONQUEST_TEST_CLIENT_SECRET", "s3cret")
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, func(c *EndpointConfig) {
		c.Auth = AuthConfig{Type: AuthClientCredentials, TokenURL: idp.URL, ClientID: "conquest", ClientSecretEnv: "CONQUEST_TEST_CLIENT_SECRET"}
	})

	for range 3 {
		if err := b.Submit(context.Background(), newTask()); err != nil {
			t.Fatalf("submit: %v", err)
		}
	}

	if tokenCalls != 1 {
		t.Errorf("token requests = %d, want 1", tokenCalls)
	}
	if got := fake.headers[2].Get("Authorization"); got != "Bearer tok" {
		t.Errorf("Authorization = %q", got)
	}
}

func TestValidate(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg EndpointConfig
		ok  bool
	}{
		"minimal":                {EndpointConfig{Name: "a", URL: "https://tes.example.org/v1"}, true},
		"reserved name":          {EndpointConfig{Name: "local", URL: "https://x"}, false},
		"bad name":               {EndpointConfig{Name: "A_b", URL: "https://x"}, false},
		"relative url":           {EndpointConfig{Name: "a", URL: "/v1"}, false},
		"credentials in url":     {EndpointConfig{Name: "a", URL: "https://u:p@x/v1"}, false},
		"endpoint style no host": {EndpointConfig{Name: "a", URL: "https://x", S3URLStyle: S3StyleEndpoint}, false},
		"unknown style":          {EndpointConfig{Name: "a", URL: "https://x", S3URLStyle: "path"}, false},
		"basic without password": {EndpointConfig{Name: "a", URL: "https://x", Auth: AuthConfig{Type: AuthBasic, Username: "u"}}, false},
		"authorization header":   {EndpointConfig{Name: "a", URL: "https://x", Headers: map[string]string{"Authorization": "x"}}, false},
	} {
		err := tc.cfg.Validate()
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok=%v", name, err, tc.ok)
		}
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestTES10DowngradesCompatibleTasksAndRefusesOthers(t *testing.T) {
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, func(c *EndpointConfig) { c.TESVersion = TES10 })
	task := newTask()
	task.TaskRequestPayload = json.RawMessage(strings.Replace(storedTask, `"backend_parameters": {"k": "v"}`, `"backend_parameters_strict": false`, 1))

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if res := fake.created[0]["resources"].(map[string]any); res["backend_parameters_strict"] != nil {
		t.Errorf("1.1 field sent to a 1.0 endpoint: %v", res)
	}

	glob := newTask()
	glob.TaskRequestPayload = json.RawMessage(strings.Replace(storedTask, `"path": "/work/out file.txt"`, `"path": "/work/*.txt", "path_prefix": "/work"`, 1))
	err := b.Submit(context.Background(), glob)
	var se *SubmitError
	if !errors.As(err, &se) || !se.Refused || !strings.Contains(err.Error(), "wildcard outputs") || len(fake.created) != 1 {
		t.Fatalf("err = %v, requests = %d; want refused before sending", err, len(fake.created))
	}
}

type fakeStorage struct{ objects map[string][]string }

// EntryURL names the grant in the fake capability, so tests see which
// entry got which.
func (f fakeStorage) EntryURL(taskID, bucket, key string, grant Grant) string {
	name := "r"
	if grant.Write {
		name = "w"
	}
	name += map[Scope]string{ScopeObject: "", ScopePrefix: "p", ScopeNamePrefix: "n", ScopeTree: "o"}[grant.Scope]
	if grant.Key != "" {
		name += ":" + grant.Key
	}
	if grant.Attempt != 0 {
		name += "@" + strconv.FormatInt(grant.Attempt, 10)
	}
	return "https://gw.example.org/storage/v1/t/" + taskID + "/" + bucket + "/" + key + "?cap=" + name
}

func (f fakeStorage) ListPrefix(_ context.Context, bucket, prefix string) ([]string, error) {
	return f.objects[bucket+"/"+prefix], nil
}

func TestGatewayStyle(t *testing.T) {
	fake := &fakeTES{}
	st := fakeStorage{objects: map[string][]string{
		"conquest/run/bundle/": {"run/bundle/Snakefile", "run/bundle/scripts/a.py", "run/bundle/../x", "run/bundle/./y"},
	}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg := EndpointConfig{Name: "gw", URL: srv.URL + "/ga4gh/tes/v1", S3URLStyle: S3StyleGateway}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	b := New(cfg, "c", st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	task := newTask()
	task.TaskRequestPayload = json.RawMessage(`{
		"executors": [{"image": "busybox", "command": ["true"]}],
		"inputs": [
			{"url": "s3://conquest/run/bundle", "path": "/work/workflow", "type": "DIRECTORY"},
			{"url": "s3://conquest/run/work/.command.sh", "path": "/work/.command.sh"},
			{"url": "https://example.org/ref.fa", "path": "/work/ref.fa"}
		],
		"outputs": [
			{"url": "s3://conquest/run/work", "path": "/work/*.txt", "path_prefix": "/work"},
			{"url": "s3://conquest/run/work/.exitcode", "path": "/work/.exitcode"},
			{"url": "s3://conquest/run/results/dir", "path": "/work/dir", "type": "DIRECTORY"}
		]
	}`)

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}

	var paths, urls []string
	for _, in := range fake.created[0]["inputs"].([]any) {
		paths = append(paths, in.(map[string]any)["path"].(string))
		urls = append(urls, in.(map[string]any)["url"].(string))
	}
	// keys with dot segments are left out
	wantPaths := []string{"/work/workflow/Snakefile", "/work/workflow/scripts/a.py", "/work/.command.sh", "/work/ref.fa"}
	if strings.Join(paths, ",") != strings.Join(wantPaths, ",") {
		t.Errorf("input paths = %v", paths)
	}
	// each input, also each file of an expanded DIRECTORY input, gets a
	// read capability for its own object
	wantURLs := []string{
		"https://gw.example.org/storage/v1/t/t1/conquest/run/bundle/Snakefile?cap=r",
		"https://gw.example.org/storage/v1/t/t1/conquest/run/bundle/scripts/a.py?cap=r",
		"https://gw.example.org/storage/v1/t/t1/conquest/run/work/.command.sh?cap=r",
		"https://example.org/ref.fa",
	}
	if strings.Join(urls, ",") != strings.Join(wantURLs, ",") {
		t.Errorf("input urls = %v", urls)
	}
	// each output gets a write capability for its own object or prefix
	urls = nil
	for _, out := range fake.created[0]["outputs"].([]any) {
		urls = append(urls, out.(map[string]any)["url"].(string))
	}
	wantURLs = []string{
		"https://gw.example.org/storage/v1/t/t1/conquest/run/work?cap=wp",                    // wildcard
		"https://gw.example.org/storage/v1/t/t1/conquest/run/work/.exitcode?cap=w",           // FILE
		"https://gw.example.org/storage/v1/t/t1/conquest/run/results/dir?cap=wp",             // DIRECTORY
		"https://gw.example.org/storage/v1/t/t1/conquest/run/work?cap=wn:run/work/.command.", // .command.* added for Nextflow
	}
	if strings.Join(urls, ",") != strings.Join(wantURLs, ",") {
		t.Errorf("output urls = %v", urls)
	}
}

// Every entry URL is minted for the task's current submission attempt.
func TestGatewayStyleMintsForTheAttempt(t *testing.T) {
	fake := &fakeTES{}
	st := fakeStorage{objects: map[string][]string{"conquest/run/bundle/": {"run/bundle/Snakefile"}}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg := EndpointConfig{Name: "gw", URL: srv.URL + "/ga4gh/tes/v1", S3URLStyle: S3StyleGateway}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	b := New(cfg, "c", st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	task := newTask()
	task.CapAttempt = 7
	task.TaskRequestPayload = json.RawMessage(`{
		"executors": [{"image": "busybox", "command": ["true"]}],
		"inputs": [
			{"url": "s3://conquest/run/bundle", "path": "/work/workflow", "type": "DIRECTORY"},
			{"url": "s3://conquest/run/work/.command.sh", "path": "/work/.command.sh"}
		],
		"outputs": [
			{"url": "s3://conquest/run/work", "path": "/work/*.txt", "path_prefix": "/work"},
			{"url": "s3://conquest/run/work/.exitcode", "path": "/work/.exitcode"}
		]
	}`)
	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}
	n := 0
	for _, field := range []string{"inputs", "outputs"} {
		for _, e := range fake.created[0][field].([]any) {
			u := e.(map[string]any)["url"].(string)
			n++
			if !strings.HasSuffix(u, "@7") {
				t.Errorf("%s url %s: not minted for attempt 7", field, u)
			}
		}
	}
	if n < 4 {
		t.Errorf("only %d entries checked", n)
	}
}

// FILE outputs sent as single-file wildcards on their directory's URL get
// an exact capability for their object.
func TestGatewayStyleOptionalFileOutputs(t *testing.T) {
	fake := &fakeTES{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg := EndpointConfig{Name: "gw", URL: srv.URL + "/ga4gh/tes/v1", S3URLStyle: S3StyleGateway, OptionalFileOutputs: true}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	b := New(cfg, "c", fakeStorage{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	task := newTask()
	task.TaskRequestPayload = json.RawMessage(`{
		"executors": [{"image": "busybox", "command": ["true"]}],
		"outputs": [{"url": "s3://conquest/run/out/report.txt", "path": "/work/report.txt"}]
	}`)

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}
	out := fake.created[0]["outputs"].([]any)[0].(map[string]any)
	if out["url"] != "https://gw.example.org/storage/v1/t/t1/conquest/run/out/?cap=w:run/out/report.txt" {
		t.Errorf("output = %v", out)
	}
}

// An exact wildcard on the work dir (an nf-ga4gh output without a type)
// gets a write capability for its name, as a file or a directory, not for
// the work dir; a genuine wildcard keeps the one for the work dir.
func TestGatewayStyleExactWildcard(t *testing.T) {
	fake := &fakeTES{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg := EndpointConfig{Name: "gw", URL: srv.URL + "/ga4gh/tes/v1", S3URLStyle: S3StyleGateway}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	b := New(cfg, "c", fakeStorage{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	task := newTask()
	task.TaskRequestPayload = json.RawMessage(`{
		"executors": [{"image": "busybox", "command": ["true"]}],
		"outputs": [
			{"url": "s3://conquest/run/work", "path": "/work/inde[*x]", "path_prefix": "/work"},
			{"url": "s3://conquest/run/work", "path": "/work/*.txt", "path_prefix": "/work"}
		]
	}`)

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}
	var urls []string
	for _, out := range fake.created[0]["outputs"].([]any) {
		urls = append(urls, out.(map[string]any)["url"].(string))
	}
	want := []string{
		"https://gw.example.org/storage/v1/t/t1/conquest/run/work?cap=wo:run/work/index",
		"https://gw.example.org/storage/v1/t/t1/conquest/run/work?cap=wp",
	}
	if strings.Join(urls, ",") != strings.Join(want, ",") {
		t.Errorf("output urls = %v, want %v", urls, want)
	}
}

// taskListerStorage lists only per task (with the task's run's credentials).
type taskListerStorage struct {
	fakeStorage
	listed []string
}

func (f *taskListerStorage) ListPrefix(context.Context, string, string) ([]string, error) {
	return nil, errors.New("listing without the task")
}

func (f *taskListerStorage) ListTaskPrefix(_ context.Context, taskID, bucket, prefix string) ([]string, error) {
	f.listed = append(f.listed, taskID+":"+bucket+"/"+prefix)
	return f.objects[bucket+"/"+prefix], nil
}

// A Storage that lists per task expands directory inputs with the task.
func TestGatewayStyleListsWithTheTask(t *testing.T) {
	fake := &fakeTES{}
	st := &taskListerStorage{fakeStorage: fakeStorage{objects: map[string][]string{
		"run-a/run/bundle/": {"run/bundle/Snakefile"},
	}}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cfg := EndpointConfig{Name: "gw", URL: srv.URL + "/ga4gh/tes/v1", S3URLStyle: S3StyleGateway}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	b := New(cfg, "c", st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	task := newTask()
	task.TaskRequestPayload = json.RawMessage(`{
		"executors": [{"image": "busybox", "command": ["true"]}],
		"inputs": [{"url": "s3://run-a/run/bundle", "path": "/work/workflow", "type": "DIRECTORY"}]
	}`)

	if err := b.Submit(context.Background(), task); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if len(st.listed) != 1 || st.listed[0] != "t1:run-a/run/bundle/" {
		t.Fatalf("listed %v", st.listed)
	}
	inputs := fake.created[0]["inputs"].([]any)
	if len(inputs) != 1 || inputs[0].(map[string]any)["path"] != "/work/workflow/Snakefile" {
		t.Fatalf("inputs = %v", inputs)
	}
}

func TestGatewayStyleWithoutGatewayIsRefused(t *testing.T) {
	b, _ := newTestBackend(t, &fakeTES{}, func(c *EndpointConfig) { c.S3URLStyle = S3StyleGateway })

	err := b.Submit(context.Background(), newTask())

	var se *SubmitError
	if !errors.As(err, &se) || !se.Refused {
		t.Fatalf("err = %v", err)
	}
}
