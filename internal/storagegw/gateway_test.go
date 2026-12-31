package storagegw

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/anuragxxd/conquest/internal/domain"
)

type tasks map[string]*domain.Task

func (t tasks) Get(_ context.Context, id string) (*domain.Task, error) {
	if task, ok := t[id]; ok {
		return task, nil
	}
	return nil, errors.New("not found")
}

// runIn is the state of every run.
type runIn domain.State

func (s runIn) GetStatus(context.Context, string) (domain.State, error) {
	return domain.State(s), nil
}

type presigner struct{ calls []string }

func (p *presigner) Presign(_ context.Context, method, bucket, key string, _ time.Duration) (*url.URL, error) {
	p.calls = append(p.calls, method+" "+bucket+"/"+key)
	return &url.URL{Scheme: "http", Host: "s3.example.org", Path: "/" + bucket + "/" + key,
		RawQuery: "X-Amz-Signature=sig&method=" + method}, nil
}

const request = `{
	"inputs": [
		{"url": "s3://conquest/run/work/ab/.command.sh", "path": "/work/.command.sh"},
		{"url": "s3://conquest/run/bundle", "path": "/work/workflow", "type": "DIRECTORY"},
		{"content": "x", "path": "/work/x"}
	],
	"outputs": [
		{"url": "s3://conquest/run/work/ab/.exitcode", "path": "/work/.exitcode"},
		{"url": "s3://conquest/run/work/ab", "path": "/work/*.html", "path_prefix": "/work"},
		{"url": "s3://conquest/run/results/dir", "path": "/work/dir", "type": "DIRECTORY"}
	]
}`

var secret = []byte(strings.Repeat("s", 32))

func newGateway(t *testing.T, task *domain.Task) (*Gateway, *presigner, http.Handler) {
	t.Helper()
	return newGatewayWith(t, task, Config{Secret: secret})
}

// newGatewayWith creates a gateway for task t1 with cfg's keys and legacy
// setting.
func newGatewayWith(t *testing.T, task *domain.Task, cfg Config) (*Gateway, *presigner, http.Handler) {
	t.Helper()
	p := &presigner{}
	cfg.PublicURL = "http://conquest.example.org:30794/"
	cfg.Buckets = []string{"conquest"}
	gw, err := New(cfg, tasks{"t1": task}, runIn(domain.StateRunning), p, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	gw.Routes(r)
	return gw, p, r
}

// taskURL is the object URL below a task-wide capability (TaskRoot on the
// public URL), as Conquest's own task pods build it.
func taskURL(gw *Gateway, taskID, bucket, key string) string {
	return objectBelow(gw.TaskRoot(gw.cfg.PublicURL, taskID), bucket+"/"+key)
}

// objectBelow appends a path to a capability URL, keeping its query, as
// remote filers do for files below DIRECTORY and wildcard outputs.
func objectBelow(capURL, rel string) string {
	base, query, _ := strings.Cut(capURL, "?")
	segments := strings.Split(rel, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	out := strings.TrimRight(base, "/") + "/" + strings.Join(segments, "/")
	if query != "" {
		out += "?" + query
	}
	return out
}

// withKey replaces the bucket and key of a capability URL, keeping its
// task and query: a capability used for another object.
func withKey(t *testing.T, capURL, bucket, key string) string {
	t.Helper()
	u, err := url.Parse(capURL)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(strings.TrimPrefix(u.EscapedPath(), RoutePrefix+"/"), "/", 2)
	return objectBelow(u.Scheme+"://"+u.Host+RoutePrefix+"/"+parts[0]+"?"+u.RawQuery, bucket+"/"+key)
}

func activeTask() *domain.Task {
	return &domain.Task{TaskID: "t1", State: domain.StateRunning, TaskRequestPayload: json.RawMessage(request),
		CreatedAt: time.Now().Add(-time.Minute)}
}

func do(t *testing.T, h http.Handler, method, rawURL string) *httptest.ResponseRecorder {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, u.RequestURI(), nil))
	return rec
}

func TestURLRoundTrip(t *testing.T) {
	gw, p, h := newGateway(t, activeTask())

	u := taskURL(gw, "t1", "conquest", "run/work/ab/.command.sh")
	if !strings.HasPrefix(u, "http://conquest.example.org:30794/storage/v1/t/t1/conquest/run/work/ab/.command.sh?cap=") {
		t.Fatalf("url = %s", u)
	}
	rec := do(t, h, http.MethodGet, u)

	if rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "conquest/run/work/ab/.command.sh?") {
		t.Errorf("Location = %s", loc)
	}
	if len(p.calls) != 1 || p.calls[0] != "GET conquest/run/work/ab/.command.sh" {
		t.Errorf("presigned = %v", p.calls)
	}
}

func TestScope(t *testing.T) {
	gw, _, h := newGateway(t, activeTask())
	for _, tc := range []struct {
		method, key string
		want        int
	}{
		{http.MethodGet, "run/work/ab/.command.sh", http.StatusTemporaryRedirect},  // FILE input
		{http.MethodHead, "run/work/ab/.command.sh", http.StatusTemporaryRedirect}, // HEAD of an input
		{http.MethodGet, "run/bundle/Snakefile", http.StatusTemporaryRedirect},     // below a DIRECTORY input
		{http.MethodGet, "run/bundle-other/x", http.StatusForbidden},               // sibling prefix
		{http.MethodGet, "run/work/ab/.exitcode", http.StatusForbidden},            // an output, not an input
		{http.MethodPut, "run/work/ab/.command.sh", http.StatusForbidden},          // an input, also below a wildcard output
		{http.MethodPut, "run/work/ab/.exitcode", http.StatusTemporaryRedirect},    // FILE output
		{http.MethodPut, "run/work/ab/report.html", http.StatusTemporaryRedirect},  // below a wildcard output
		{http.MethodPut, "run/results/dir/a/b.txt", http.StatusTemporaryRedirect},  // below a DIRECTORY output
		{http.MethodPut, "run/results/other.txt", http.StatusForbidden},            // next to a DIRECTORY output
		{http.MethodPut, "run/bundle/Snakefile", http.StatusForbidden},             // an input
		{http.MethodPut, "other-run/work/ab/.exitcode", http.StatusForbidden},      // another run
	} {
		rec := do(t, h, tc.method, taskURL(gw, "t1", "conquest", tc.key))
		if rec.Code != tc.want {
			t.Errorf("%s %s: status = %d, want %d", tc.method, tc.key, rec.Code, tc.want)
		}
	}
}

func TestRefusals(t *testing.T) {
	gw, p, h := newGateway(t, activeTask())
	good := taskURL(gw, "t1", "conquest", "run/work/ab/.command.sh")

	forged := good[:len(good)-2] + "xx"
	if rec := do(t, h, http.MethodGet, forged); rec.Code != http.StatusNotFound {
		t.Errorf("forged signature: status = %d", rec.Code)
	}
	otherTask := strings.Replace(good, "/t/t1/", "/t/t2/", 1)
	if rec := do(t, h, http.MethodGet, otherTask); rec.Code != http.StatusNotFound {
		t.Errorf("signature of another task: status = %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, taskURL(gw, "t1", "elsewhere", "run/work/ab/.command.sh")); rec.Code != http.StatusForbidden {
		t.Errorf("unserved bucket: status = %d", rec.Code)
	}
	traversal := strings.Replace(good, "run/work/ab/.command.sh", "run/work/ab/../../secrets", 1)
	if rec := do(t, h, http.MethodGet, traversal); rec.Code != http.StatusBadRequest {
		t.Errorf("traversal: status = %d", rec.Code)
	}
	if rec := do(t, h, http.MethodDelete, good); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: status = %d", rec.Code)
	}
	if len(p.calls) != 0 {
		t.Errorf("presigned on refusals: %v", p.calls)
	}
}

func TestEndedTasks(t *testing.T) {
	task := activeTask()
	gw, _, h := newGateway(t, task)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	gw.now = func() time.Time { return now }
	u := taskURL(gw, "t1", "conquest", "run/work/ab/.exitcode")

	task.State = domain.StateComplete
	finished := now.Add(-5 * time.Minute)
	task.FinishedAt = &finished
	if rec := do(t, h, http.MethodPut, u); rec.Code != http.StatusTemporaryRedirect {
		t.Errorf("within grace: status = %d", rec.Code)
	}
	finished = now.Add(-11 * time.Minute)
	if rec := do(t, h, http.MethodPut, u); rec.Code != http.StatusGone {
		t.Errorf("after grace: status = %d", rec.Code)
	}
}

func TestKeysWithSpecialCharacters(t *testing.T) {
	task := activeTask()
	task.TaskRequestPayload = json.RawMessage(`{"inputs": [{"url": "s3://conquest/run/a%20b/c%25d%23e.txt", "path": "/x"}]}`)
	gw, p, h := newGateway(t, task)

	rec := do(t, h, http.MethodGet, taskURL(gw, "t1", "conquest", "run/a b/c%d#e.txt"))

	if rec.Code != http.StatusTemporaryRedirect || p.calls[0] != "GET conquest/run/a b/c%d#e.txt" {
		t.Fatalf("status = %d, presigned = %v", rec.Code, p.calls)
	}
}

func TestNewValidates(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, cfg := range map[string]Config{
		"relative url": {PublicURL: "/storage", Secret: secret, Buckets: []string{"b"}},
		"short secret": {PublicURL: "https://x", Secret: []byte("short"), Buckets: []string{"b"}},
		"no bucket":    {PublicURL: "https://x", Secret: secret},
		"bad key ID":   {PublicURL: "https://x", Secret: secret, Buckets: []string{"b"}, KeyID: "a.b"},
		"long key ID":  {PublicURL: "https://x", Secret: secret, Buckets: []string{"b"}, KeyID: strings.Repeat("k", 33)},
		"short previous secret": {PublicURL: "https://x", Secret: secret, Buckets: []string{"b"},
			PreviousSecret: []byte("short"), PreviousUntil: time.Now().Add(time.Hour)},
		"previous secret without end": {PublicURL: "https://x", Secret: secret, Buckets: []string{"b"},
			PreviousSecret: []byte(strings.Repeat("p", 32))},
		"previous key ID as current": {PublicURL: "https://x", Secret: secret, Buckets: []string{"b"}, KeyID: "k1",
			PreviousSecret: []byte(strings.Repeat("p", 32)), PreviousKeyID: "k1", PreviousUntil: time.Now().Add(time.Hour)},
		"previous key ID without secret": {PublicURL: "https://x", Secret: secret, Buckets: []string{"b"}, PreviousKeyID: "k1"},
		"previous end without secret":    {PublicURL: "https://x", Secret: secret, Buckets: []string{"b"}, PreviousUntil: time.Now()},
		"previous secret as current": {PublicURL: "https://x", Secret: secret, Buckets: []string{"b"},
			PreviousSecret: secret, PreviousKeyID: "old", PreviousUntil: time.Now().Add(time.Hour)},
	} {
		if _, err := New(cfg, tasks{}, runIn(domain.StateRunning), &presigner{}, log); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// A task's request allows an exact wildcard output (nf-ga4gh's `inde[*x]`)
// its name as a file or a directory, not the whole work dir; genuine and
// malformed wildcards keep the keys below their URL.
func TestScopeExactWildcard(t *testing.T) {
	task := activeTask()
	task.TaskRequestPayload = []byte(`{"outputs": [
		{"url": "s3://conquest/run/work/ab", "path": "/work/inde[*x]", "path_prefix": "/work"},
		{"url": "s3://conquest/run/work/ab", "path": "/work/ou[t]/su[*b]", "path_prefix": "/work"},
		{"url": "s3://conquest/run/work/cd", "path": "/work/*.html", "path_prefix": "/work"},
		{"url": "s3://conquest/run/work/ef", "path": "/work/{x,y}.tx[*t]", "path_prefix": "/work"},
		{"url": "s3://conquest/run/work/gh", "path": "/work/inde[*x]"}
	]}`)
	gw, _, h := newGateway(t, task)
	for key, want := range map[string]int{
		"run/work/ab/index":          http.StatusTemporaryRedirect,
		"run/work/ab/index/sub/file": http.StatusTemporaryRedirect,
		"run/work/ab/out/sub":        http.StatusTemporaryRedirect,
		"run/work/ab/out/sub/x":      http.StatusTemporaryRedirect,
		"run/work/ab/index2":         http.StatusForbidden,
		"run/work/ab/index.bak":      http.StatusForbidden,
		"run/work/ab/out/other":      http.StatusForbidden,
		"run/work/ab/.command.sh":    http.StatusForbidden,
		"run/work/cd/report.html":    http.StatusTemporaryRedirect, // genuine wildcard
		"run/work/ef/anything":       http.StatusTemporaryRedirect, // brace group: as before
		"run/work/gh/anything":       http.StatusTemporaryRedirect, // no path_prefix: as before
	} {
		if rec := do(t, h, http.MethodPut, taskURL(gw, "t1", "conquest", key)); rec.Code != want {
			t.Errorf("PUT %s: status = %d, want %d", key, rec.Code, want)
		}
	}
}

// A FILE output allows its own key and, as a directory, the keys below it;
// siblings only as Nextflow control files next to .exitcode.
func TestScopeFileOutput(t *testing.T) {
	task := activeTask()
	task.TaskRequestPayload = []byte(`{
		"inputs": [
			{"url": "s3://conquest/run/work/ab/.command.sh", "path": "/work/.command.sh"},
			{"url": "s3://conquest/run/work/ab/index/in.txt", "path": "/work/index/in.txt"}
		],
		"outputs": [
			{"url": "s3://conquest/run/work/ab/.exitcode", "path": "/work/.exitcode"},
			{"url": "s3://conquest/run/work/ab/index", "path": "/work/index"}
		]
	}`)
	gw, _, h := newGateway(t, task)
	for key, want := range map[string]int{
		"run/work/ab/.exitcode":    http.StatusTemporaryRedirect,
		"run/work/ab/index":        http.StatusTemporaryRedirect,
		"run/work/ab/index/a/b":    http.StatusTemporaryRedirect,
		"run/work/ab/index/in.txt": http.StatusForbidden, // an input
		"run/work/ab/index2":       http.StatusForbidden,
		"run/work/ab/sibling":      http.StatusForbidden,
		"run/work/ab/.command.env": http.StatusTemporaryRedirect,
		"run/work/ab/.command.sh":  http.StatusForbidden,
		"run/work/ab/.command.run": http.StatusForbidden,
	} {
		if rec := do(t, h, http.MethodPut, taskURL(gw, "t1", "conquest", key)); rec.Code != want {
			t.Errorf("PUT %s: status = %d, want %d", key, rec.Code, want)
		}
	}
}

// Entry capabilities that cover an input don't allow writing it: a wildcard
// output's on the work dir, and the control files'.
func TestEntryCapabilitiesNeverWriteInputs(t *testing.T) {
	gw, p, h := newGateway(t, activeTask())
	for name, grant := range map[string]Grant{
		"wildcard":      {Write: true, Scope: Prefix},
		"control files": {Write: true, Scope: NamePrefix, Key: "run/work/ab/.command."},
	} {
		u := gw.EntryURL("t1", "conquest", "run/work/ab", grant)
		if rec := do(t, h, http.MethodPut, objectBelow(u, ".command.sh")); rec.Code != http.StatusForbidden {
			t.Errorf("%s: PUT of an input: status = %d, want 403", name, rec.Code)
		}
	}
	// other spellings of its key, one object for some stores
	u := gw.EntryURL("t1", "conquest", "run/work/ab", Grant{Write: true, Scope: Prefix})
	for _, name := range []string{"/.command.sh", `\.command.sh`, ".command.sh/"} {
		if rec := do(t, h, http.MethodPut, objectBelow(u, name)); rec.Code != http.StatusForbidden {
			t.Errorf("PUT %s: status = %d, want 403", name, rec.Code)
		}
	}
	if rec := do(t, h, http.MethodPut, objectBelow(u, `x\..\..\other`)); rec.Code == http.StatusTemporaryRedirect {
		t.Error("a key with a dot segment between backslashes was presigned")
	}
	if len(p.calls) != 0 {
		t.Errorf("presigned = %v", p.calls)
	}
}
