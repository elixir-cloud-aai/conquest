package runfiles

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/anuragxxd/conquest/internal/ownership"
)

// getAccept requests path as owner ("": unscoped) with one Accept header
// line per accept value.
func (f *fixture) getAccept(path, owner string, accept ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for _, a := range accept {
		if a != "" {
			req.Header.Add("Accept", a)
		}
	}
	if owner != "" {
		req = req.WithContext(ownership.NewContext(req.Context(), ownership.Owner{ID: owner}))
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

// With Accept: application/json, the owner gets the presigned URL and its
// expiry as JSON instead of a redirect, for browser clients that navigate
// to it.
func TestJSONModeGivesThePresignedURL(t *testing.T) {
	f := newFixture(t, "conquest")
	now := time.Date(2026, 12, 6, 18, 0, 0, 0, time.FixedZone("CET", 3600))
	f.server.now = func() time.Time { return now }
	for _, accept := range []string{
		"application/json",
		"application/json; charset=utf-8",
		"text/html;q=0.9, application/json",
		"application/json, */*",
		`text/html;x="a,b", application/json`,
		`application/json;x="a,\"b,c"`,
	} {
		rec := f.getAccept(files+"logs/run.log", "alice", accept)
		if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" {
			t.Fatalf("Accept %q: %d, Location %q; want 200 without redirect", accept, rec.Code, rec.Header().Get("Location"))
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") ||
			rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Header().Get("Vary"), "Accept") {
			t.Errorf("Accept %q: headers %v", accept, rec.Header())
		}
		var body fileLink
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("Accept %q: body %s: %v", accept, rec.Body, err)
		}
		if want := presigned("conquest/v1/workflow-runs/" + runID + "/logs/run.log").String(); body.URL != want {
			t.Errorf("Accept %q: url %q, want %q", accept, body.URL, want)
		}
		if body.ExpiresAt != "2026-12-06T17:05:00Z" {
			t.Errorf("Accept %q: expires_at %q, want now + 5m in UTC", accept, body.ExpiresAt)
		}
	}
}

// Without JSON in Accept the route redirects, as before; the redirect also
// varies by Accept.
func TestRedirectStaysTheDefault(t *testing.T) {
	f := newFixture(t, "conquest")
	for _, accept := range []string{"", "*/*", "text/html", "application/json;q=0", "application/json;q=0.0", "application/json;q=abc", ";;;", "application/json;q=NaN", "application/json;q=2", "application/jsonx"} {
		rec := f.getAccept(files+"logs/run.log", "alice", accept)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") == "" || !strings.Contains(rec.Header().Get("Vary"), "Accept") {
			t.Errorf("Accept %q: %d, headers %v; want 302 with Location", accept, rec.Code, rec.Header())
		}
	}
}

// JSON mode answers errors as the redirect does, and hands out no URL.
func TestJSONModeKeepsTheChecks(t *testing.T) {
	f := newFixture(t, "conquest")
	for name, tc := range map[string]struct {
		path, owner string
		want        int
	}{
		"other caller":   {files + "logs/run.log", "bob", http.StatusNotFound},
		"unscoped":       {files + "logs/run.log", "", http.StatusNotFound},
		"outside prefix": {files + "request/run-request.json", "alice", http.StatusNotFound},
		"missing object": {files + "logs/missing.log", "alice", http.StatusNotFound},
		"traversal":      {files + "logs/%2E%2E/request/run-request.json", "alice", http.StatusNotFound},
	} {
		rec := f.getAccept(tc.path, tc.owner, "application/json")
		if rec.Code != tc.want || strings.Contains(rec.Body.String(), "X-Amz-Signature") {
			t.Errorf("%s: %d %s, want %d without URL", name, rec.Code, rec.Body, tc.want)
		}
	}
	if len(f.objects.presign) != 0 {
		t.Errorf("presigned %v, want nothing", f.objects.presign)
	}

	failing := newFixture(t, "conquest")
	s, err := New(Config{}, failing.runs, failingStorage{failing.objects, "presign"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Get(RoutePattern, s.ServeHTTP)
	failing.router = r
	if rec := failing.getAccept(files+"logs/run.log", "alice", "application/json"); rec.Code != http.StatusBadGateway {
		t.Errorf("failing presign: %d, want 502", rec.Code)
	}
}

// The JSON expiry follows the configured URL expiry.
func TestJSONModeExpiryFollowsTheConfig(t *testing.T) {
	f := newFixture(t, "conquest")
	s, err := New(Config{Expiry: 2 * time.Minute}, f.runs, access{f.objects}, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 6, 17, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	r := chi.NewRouter()
	r.Get(RoutePattern, s.ServeHTTP)
	f.router = r
	rec := f.getAccept(files+"logs/run.log", "alice", "application/json")
	if !strings.Contains(rec.Body.String(), `"expires_at":"2026-12-06T17:02:00Z"`) {
		t.Errorf("body %s, want expires_at now + 2m", rec.Body)
	}
}

// Accept may come as several header lines; any one with JSON counts.
func TestJSONModeAcrossAcceptLines(t *testing.T) {
	f := newFixture(t, "conquest")
	if rec := f.getAccept(files+"logs/run.log", "alice", "text/html", "application/json"); rec.Code != http.StatusOK {
		t.Errorf("two Accept lines: %d, want 200", rec.Code)
	}
	if rec := f.getAccept(files+"logs/run.log", "alice", "text/html", "*/*"); rec.Code != http.StatusFound {
		t.Errorf("two Accept lines without JSON: %d, want 302", rec.Code)
	}
}

// expires_at never promises more than the presigned URL holds: whole
// seconds from a whole-second time before signing.
func TestJSONModeExpiryInWholeSeconds(t *testing.T) {
	f := newFixture(t, "conquest")
	s, err := New(Config{Expiry: 1500 * time.Millisecond}, f.runs, access{f.objects}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Date(2026, 12, 6, 17, 0, 0, 900_000_000, time.UTC) }
	r := chi.NewRouter()
	r.Get(RoutePattern, s.ServeHTTP)
	f.router = r
	rec := f.getAccept(files+"logs/run.log", "alice", "application/json")
	if !strings.Contains(rec.Body.String(), `"expires_at":"2026-12-06T17:00:01Z"`) {
		t.Errorf("body %s, want expires_at at 17:00:01", rec.Body)
	}
	if last := f.objects.presign[len(f.objects.presign)-1]; !strings.HasSuffix(last, " 1s") {
		t.Errorf("presigned %q, want 1s", last)
	}
}

func TestSplitAccept(t *testing.T) {
	got := strings.Join(splitAccept(`a;x="1,2", b;y="q\",r", c`), "|")
	if want := `a;x="1,2"| b;y="q\",r"| c`; got != want {
		t.Errorf("split %q, want %q", got, want)
	}
}
