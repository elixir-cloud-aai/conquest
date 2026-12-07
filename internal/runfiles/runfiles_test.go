package runfiles

import (
	"context"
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
	"github.com/anuragxxd/conquest/internal/objstore"
	"github.com/anuragxxd/conquest/internal/ownership"
	"github.com/anuragxxd/conquest/internal/repository/pg"
	"github.com/anuragxxd/conquest/internal/runbucket"
	"github.com/anuragxxd/conquest/internal/storage"
)

const runID = "0193a1b2-run"

var deletedAt = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

// ownedRuns holds runs by owner, scoped as the repository scopes them: a
// context with an owner sees only that owner's runs.
type ownedRuns struct {
	runs  map[string]*domain.Run
	owner map[string]string
	err   error
}

func (o *ownedRuns) Run(ctx context.Context, id string) (*domain.Run, error) {
	if o.err != nil {
		return nil, o.err
	}
	run, ok := o.runs[id]
	if !ok {
		return nil, pg.ErrNotFound
	}
	if who, scoped := ownership.FromContext(ctx); scoped && who.ID != o.owner[id] {
		return nil, pg.ErrNotFound
	}
	return run, nil
}

func (o *ownedRuns) LayoutOf(run *domain.Run) storage.Layout {
	bucket, err := runbucket.BucketOf(run.RunRootURI)
	if err != nil {
		bucket = "conquest"
	}
	return storage.Layout{Bucket: bucket, Version: "v1"}
}

// bucketObjects is one bucket with some keys; it presigns as S3 would, on a
// public endpoint.
type bucketObjects struct {
	objstore.Client
	bucket  string
	keys    map[string]bool
	presign []string          // presigned "METHOD bucket/key expiry"
	params  []url.Values      // the response overrides of each presigned URL
	content map[string][]byte // the keys' bytes (inline mode); none: empty
	reads   []string          // inline reads "key offset length etag"
}

func (b *bucketObjects) Exists(_ context.Context, bucket, key string) (bool, error) {
	return bucket == b.bucket && b.keys[key], nil
}

// Presign is the plain presign of runbucket.Client; the server must not
// use it, as its URLs carry no response overrides.
func (b *bucketObjects) Presign(context.Context, string, string, string, time.Duration) (*url.URL, error) {
	return nil, errors.New("Presign: use PresignGet")
}

func (b *bucketObjects) PresignGet(_ context.Context, bucket, key string, expires time.Duration, params url.Values) (*url.URL, error) {
	b.presign = append(b.presign, http.MethodGet+" "+bucket+"/"+key+" "+expires.String())
	b.params = append(b.params, params)
	return presigned(bucket + "/" + key), nil
}

// presigned is the URL bucketObjects presigns for bucket/key.
func presigned(object string) *url.URL {
	return &url.URL{Scheme: "https", Host: "s3.example.org", Path: "/" + object, RawQuery: "X-Amz-Signature=sig"}
}

// access gives every run the one bucket.
type access struct{ objects *bucketObjects }

func (a access) Client(context.Context, string) (string, runbucket.Client, error) {
	return a.objects.bucket, a.objects, nil
}

func (a access) PresignClient(context.Context, string) (string, runbucket.Client, error) {
	return a.objects.bucket, a.objects, nil
}

func run(bucket string) *domain.Run {
	return &domain.Run{RunID: runID, State: domain.StateComplete,
		RunRootURI: "s3://" + bucket + "/v1/workflow-runs/" + runID + "/"}
}

type fixture struct {
	router  chi.Router
	objects *bucketObjects
	runs    *ownedRuns
	server  *Server
}

func newFixture(t *testing.T, bucket string) *fixture {
	t.Helper()
	root := "v1/workflow-runs/" + runID + "/"
	objects := &bucketObjects{bucket: bucket, keys: map[string]bool{
		root + "logs/run.log":                             true,
		root + "logs/tasks/t1/attempt-000/executor-0.log": true,
		root + "outputs/files/out dir/result #1.txt":      true,
		root + "request/run-request.json":                 true,
		root + "work/snakemake/workspace/secret.txt":      true,
	}}
	runs := &ownedRuns{runs: map[string]*domain.Run{runID: run(bucket)}, owner: map[string]string{runID: "alice"}}
	s, err := New(Config{BaseURL: "https://conquest.example.org/"}, runs, access{objects},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Get(RoutePattern, s.ServeHTTP)
	return &fixture{router: r, objects: objects, runs: runs, server: s}
}

// get requests path (escaped as given) as owner; "" is an unscoped caller.
func (f *fixture) get(path, owner string) *httptest.ResponseRecorder {
	return f.getAccept(path, owner)
}

const files = "/ga4gh/wes/v1/runs/" + runID + "/files/"

// The owner gets a short-lived redirect to exactly the object, in the run's
// own bucket.
func TestOwnerIsRedirectedToThePresignedObject(t *testing.T) {
	for _, bucket := range []string{"conquest", "run-" + runID} { // shared and per-run buckets
		f := newFixture(t, bucket)
		for path, key := range map[string]string{
			files + "logs/run.log":                              "logs/run.log",
			files + "logs/tasks/t1/attempt-000/executor-0.log":  "logs/tasks/t1/attempt-000/executor-0.log",
			files + "outputs/files/out%20dir/result%20%231.txt": "outputs/files/out dir/result #1.txt",
		} {
			rec := f.get(path, "alice")
			if rec.Code != http.StatusFound {
				t.Fatalf("%s GET %s: %d %s, want 302", bucket, path, rec.Code, rec.Body)
			}
			want := bucket + "/v1/workflow-runs/" + runID + "/" + key
			if loc := rec.Header().Get("Location"); loc != presigned(want).String() {
				t.Errorf("%s GET %s: Location %q, want the presigned %s", bucket, path, loc, want)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("GET %s: Cache-Control %q, want no-store", path, rec.Header().Get("Cache-Control"))
			}
			if last := f.objects.presign[len(f.objects.presign)-1]; last != "GET "+want+" "+DefaultExpiry.String() {
				t.Errorf("presigned %q, want GET %s for %s", last, want, DefaultExpiry)
			}
		}
	}
}

// Other users' runs, runs that don't exist and objects that don't exist all
// answer 404, without presigning.
func TestOthersAndMissingObjectsGet404(t *testing.T) {
	f := newFixture(t, "conquest")
	for _, c := range []struct{ path, owner string }{
		{files + "logs/run.log", "mallory"},
		{"/ga4gh/wes/v1/runs/other-run/files/logs/run.log", "alice"},
		{files + "logs/missing.log", "alice"},
		{files + "outputs/files/", "alice"}, // a prefix, not an object
	} {
		if rec := f.get(c.path, c.owner); rec.Code != http.StatusNotFound {
			t.Errorf("%s as %s: %d, want 404", c.path, c.owner, rec.Code)
		}
	}
	if len(f.objects.presign) != 0 {
		t.Errorf("presigned %q, want nothing", f.objects.presign)
	}
}

// Only keys below the run's logs/ and outputs/ prefixes are served: not
// its request, its work tree or anything outside its root, however the key
// is spelled.
func TestKeysOutsideLogsAndOutputsGet404(t *testing.T) {
	f := newFixture(t, "conquest")
	for _, path := range []string{
		files + "request/run-request.json",
		files + "work/snakemake/workspace/secret.txt",
		files + "logs",
		files + "outputs",
		files + "logs/../request/run-request.json",
		files + "logs/%2E%2E/request/run-request.json",
		files + "logs%2F..%2Frequest%2Frun-request.json",
		files + "outputs/..%2F..%2F..%2Fother-run%2Flogs%2Frun.log",
		files + "logs/./run.log",
		files + "logs//run.log",
		files + "logs/%5C..%5Crequest",
		files + "logs/run.log%00",
		files + "logs/run%C2%85.log", // U+0085, a C1 control
		files + "logs/run%FF.log",    // not UTF-8
		files + "%6Cogs/run.log",     // "logs" spelled escaped: still logs, see below
	} {
		rec := f.get(path, "alice")
		if path == files+"%6Cogs/run.log" {
			// an escaped letter decodes to the same, allowed key
			if rec.Code != http.StatusFound {
				t.Errorf("%s: %d, want 302", path, rec.Code)
			}
			continue
		}
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, rec.Code)
		}
	}
	for _, p := range f.objects.presign {
		if !strings.HasSuffix(strings.Fields(p)[1], "/logs/run.log") {
			t.Errorf("presigned %q", p)
		}
	}
}

// A run whose data was deleted after the retention period has no files.
func TestDeletedRunDataGets404(t *testing.T) {
	f := newFixture(t, "conquest")
	f.runs.runs[runID].DataDeletedAt = &deletedAt
	if rec := f.get(files+"logs/run.log", "alice"); rec.Code != http.StatusNotFound {
		t.Errorf("deleted run data: %d, want 404", rec.Code)
	}
	if len(f.objects.presign) != 0 {
		t.Errorf("presigned %q, want nothing", f.objects.presign)
	}
}

// A run that can't be read is a server error, not a 404.
func TestUnreadableRunIs500(t *testing.T) {
	f := newFixture(t, "conquest")
	f.runs.err = errors.New("database down")
	if rec := f.get(files+"logs/run.log", "alice"); rec.Code != http.StatusInternalServerError {
		t.Errorf("unreadable run: %d, want 500", rec.Code)
	}
}

// URL names a run's log and output objects by their files URL, and leaves
// everything else as it is.
func TestURL(t *testing.T) {
	f := newFixture(t, "run-"+runID)
	r := f.runs.runs[runID]
	layout := f.runs.LayoutOf(r)
	root := "s3://run-" + runID + "/v1/workflow-runs/" + runID + "/"
	base := "https://conquest.example.org" + files
	for uri, want := range map[string]string{
		root + "logs/run.log":                                       base + "logs/run.log",
		root + "logs/tasks/t1/attempt-000/executor-0.log":           base + "logs/tasks/t1/attempt-000/executor-0.log",
		root + "outputs/files/out dir/result #1.txt":                base + "outputs/files/out%20dir/result%20%231.txt",
		root + "outputs/files/dir/":                                 root + "outputs/files/dir/", // directories stay s3://
		root + "request/run-request.json":                           root + "request/run-request.json",
		root + "logs/../request/run-request.json":                   root + "logs/../request/run-request.json",
		"s3://conquest/v1/workflow-runs/" + runID + "/logs/run.log": "s3://conquest/v1/workflow-runs/" + runID + "/logs/run.log", // another bucket
		"https://example.org/x":                                     "https://example.org/x",
		"plain value":                                               "plain value",
		"":                                                          "",
	} {
		if got := f.server.URL(r, layout, uri); got != want {
			t.Errorf("URL(%q) = %q, want %q", uri, got, want)
		}
	}
	// every URL it gives is one the route serves
	if rec := f.get(strings.TrimPrefix(f.server.URL(r, layout, root+"outputs/files/out dir/result #1.txt"), "https://conquest.example.org"), "alice"); rec.Code != http.StatusFound {
		t.Errorf("GET of URL's own URL: %d, want 302", rec.Code)
	}
}

// Without a base URL, URLs are paths on this server.
func TestURLWithoutBaseURL(t *testing.T) {
	s, err := New(Config{}, &ownedRuns{}, access{&bucketObjects{}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r := run("conquest")
	got := s.URL(r, storage.Layout{Bucket: "conquest", Version: "v1"}, "s3://conquest/v1/workflow-runs/"+runID+"/logs/run.log")
	if got != files+"logs/run.log" {
		t.Errorf("URL = %q, want %q", got, files+"logs/run.log")
	}
}

func TestNewRefusesBadConfig(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, cfg := range []Config{{BaseURL: "ftp://x"}, {BaseURL: "https://x/?q"}, {BaseURL: "conquest.example.org"},
		{Expiry: MaxExpiry + time.Second}, {Expiry: -time.Second}} {
		if _, err := New(cfg, &ownedRuns{}, access{&bucketObjects{}}, log); err == nil {
			t.Errorf("New(%+v): no error", cfg)
		}
	}
	if _, err := New(Config{}, nil, nil, log); err == nil {
		t.Error("New without runs and objects: no error")
	}
}

// failingStorage fails at one step: "client", "exists", "presignclient" or
// "presign".
type failingStorage struct {
	*bucketObjects
	at string
}

func (f failingStorage) Exists(ctx context.Context, bucket, key string) (bool, error) {
	if f.at == "exists" {
		return false, errors.New("S3 down")
	}
	return f.bucketObjects.Exists(ctx, bucket, key)
}

func (f failingStorage) PresignGet(ctx context.Context, bucket, key string, expires time.Duration, params url.Values) (*url.URL, error) {
	if f.at == "presign" {
		return nil, errors.New("no keys")
	}
	return f.bucketObjects.PresignGet(ctx, bucket, key, expires, params)
}

func (f failingStorage) Client(context.Context, string) (string, runbucket.Client, error) {
	if f.at == "client" {
		return "", nil, errors.New("no credentials")
	}
	return f.bucket, f, nil
}

func (f failingStorage) PresignClient(context.Context, string) (string, runbucket.Client, error) {
	if f.at == "presignclient" {
		return "", nil, errors.New("no credentials")
	}
	return f.bucket, f, nil
}

// Storage that fails is a bad gateway, never a redirect.
func TestStorageFailuresAre502(t *testing.T) {
	for _, at := range []string{"client", "exists", "presignclient", "presign"} {
		f := newFixture(t, "conquest")
		s, err := New(Config{}, f.runs, failingStorage{f.objects, at}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		r := chi.NewRouter()
		r.Get(RoutePattern, s.ServeHTTP)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, files+"logs/run.log", nil)
		r.ServeHTTP(rec, req.WithContext(ownership.NewContext(req.Context(), ownership.Owner{ID: "alice"})))
		if rec.Code != http.StatusBadGateway || rec.Header().Get("Location") != "" {
			t.Errorf("failing %s: %d, Location %q; want 502 without redirect", at, rec.Code, rec.Header().Get("Location"))
		}
		if !strings.Contains(rec.Body.String(), `"status_code":502`) {
			t.Errorf("failing %s: body %s, want a WES error", at, rec.Body)
		}
	}
}

// Config.Expiry bounds the presigned URLs; Expiry reports it.
func TestExpiryIsConfigurable(t *testing.T) {
	objects := &bucketObjects{bucket: "conquest", keys: map[string]bool{"v1/workflow-runs/" + runID + "/logs/run.log": true}}
	runs := &ownedRuns{runs: map[string]*domain.Run{runID: run("conquest")}, owner: map[string]string{runID: "alice"}}
	s, err := New(Config{Expiry: 90 * time.Second}, runs, access{objects}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Expiry() != 90*time.Second {
		t.Errorf("Expiry() = %v, want 90s", s.Expiry())
	}
	r := chi.NewRouter()
	r.Get(RoutePattern, s.ServeHTTP)
	f := &fixture{router: r, objects: objects, runs: runs, server: s}
	if rec := f.get(files+"logs/run.log", "alice"); rec.Code != http.StatusFound {
		t.Fatalf("GET: %d, want 302", rec.Code)
	}
	if got := objects.presign[0]; !strings.HasSuffix(got, " 1m30s") {
		t.Errorf("presigned %q, want an expiry of 1m30s", got)
	}
	if d, _ := New(Config{}, runs, access{objects}, nil); d.Expiry() != DefaultExpiry {
		t.Errorf("default Expiry() = %v, want %v", d.Expiry(), DefaultExpiry)
	}
}

// Runs from before auth belong to nobody: the repository's owner scope
// hides them from every caller, so their files answer 404 too.
func TestRunsFromBeforeAuthGet404(t *testing.T) {
	f := newFixture(t, "conquest")
	f.runs.owner[runID] = "" // stored without an owner
	if rec := f.get(files+"logs/run.log", "alice"); rec.Code != http.StatusNotFound {
		t.Fatalf("GET: %d, want 404", rec.Code)
	}
	if len(f.objects.presign) != 0 {
		t.Errorf("presigned %v, want nothing", f.objects.presign)
	}
}

// A caller without an ownership scope (authentication off) gets 404, never
// a redirect: the route serves only callers it can check.
func TestUnscopedCallersGet404(t *testing.T) {
	f := newFixture(t, "conquest")
	if rec := f.get(files+"logs/run.log", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unscoped GET: %d, want 404", rec.Code)
	}
	if len(f.objects.presign) != 0 {
		t.Errorf("presigned %v, want nothing", f.objects.presign)
	}
}

// slowStorage blocks Exists until its context ends.
type slowStorage struct{ *bucketObjects }

func (s slowStorage) Exists(ctx context.Context, _, _ string) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

func (s slowStorage) Client(context.Context, string) (string, runbucket.Client, error) {
	return s.bucket, s, nil
}

func (s slowStorage) PresignClient(context.Context, string) (string, runbucket.Client, error) {
	return s.bucket, s, nil
}

// Storage calls are bounded: a stalled object store answers 502 after
// Config.StorageTimeout, not never.
func TestStalledStorageTimesOut(t *testing.T) {
	f := newFixture(t, "conquest")
	s, err := New(Config{StorageTimeout: 20 * time.Millisecond}, f.runs, slowStorage{f.objects}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Get(RoutePattern, s.ServeHTTP)
	done := make(chan int, 1)
	go func() {
		rec := (&fixture{router: r}).get(files+"logs/run.log", "alice")
		done <- rec.Code
	}()
	select {
	case code := <-done:
		if code != http.StatusBadGateway {
			t.Errorf("stalled storage: %d, want 502", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stalled storage: no answer")
	}
	if d, _ := New(Config{}, f.runs, access{f.objects}, nil); d.cfg.StorageTimeout != DefaultStorageTimeout {
		t.Errorf("default storage timeout %v, want %v", d.cfg.StorageTimeout, DefaultStorageTimeout)
	}
}

func TestServable(t *testing.T) {
	for rel, want := range map[string]bool{
		"outputs/a/b.txt": true, "logs/run.log": true, "outputs/a//b": false, "outputs/../x": false,
		"outputs/a\\b": false, "outputs/a/": false, "request/x": false, "outputs/\x01": false,
	} {
		if got := Servable(rel); got != want {
			t.Errorf("Servable(%q) = %v, want %v", rel, got, want)
		}
	}
}
