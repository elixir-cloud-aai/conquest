package runfiles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/anuragxxd/conquest/internal/api"
	"github.com/anuragxxd/conquest/internal/api/tes"
	"github.com/anuragxxd/conquest/internal/api/wes"
	"github.com/anuragxxd/conquest/internal/cors"
	"github.com/anuragxxd/conquest/internal/objstore"
	"github.com/anuragxxd/conquest/internal/ownership"
	"github.com/anuragxxd/conquest/internal/runbucket"
)

// The S3 client reads objects inline.
var _ ObjectReader = (*objstore.S3Client)(nil)

const testETag = "etag-1"

func (b *bucketObjects) Stat(_ context.Context, bucket, key string) (objstore.ObjectInfo, error) {
	if bucket != b.bucket || !b.keys[key] {
		return objstore.ObjectInfo{}, fmt.Errorf("stat %s: %w", key, objstore.ErrObjectNotFound)
	}
	return objstore.ObjectInfo{Size: int64(len(b.content[key])), ETag: testETag}, nil
}

func (b *bucketObjects) GetRange(_ context.Context, bucket, key string, offset, length int64, etag string) (io.ReadCloser, error) {
	b.reads = append(b.reads, fmt.Sprintf("%s %d %d %s", key, offset, length, etag))
	data := b.content[key]
	if bucket != b.bucket || !b.keys[key] || offset+length > int64(len(data)) {
		return nil, errors.New("NoSuchKey or InvalidRange")
	}
	return io.NopCloser(bytes.NewReader(data[offset : offset+length])), nil
}

const runLog = "v1/workflow-runs/" + runID + "/logs/run.log"

// inlineFixture is a fixture whose run log holds data, with inline answers
// capped at max bytes (0: the default).
func inlineFixture(t *testing.T, data string, max int64) *fixture {
	t.Helper()
	f := newFixture(t, "conquest")
	f.objects.content = map[string][]byte{runLog: []byte(data)}
	if max != 0 {
		s, err := New(Config{InlineMaxBytes: max}, f.runs, access{f.objects}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		f.server = s
		f.router.Get(RoutePattern, s.ServeHTTP)
	}
	return f
}

// getInline requests path as owner ("": unscoped) with the given headers.
func (f *fixture) getInline(path, owner string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Add(header[i], header[i+1])
	}
	if owner != "" {
		req = req.WithContext(ownership.NewContext(req.Context(), ownership.Owner{ID: owner}))
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

// checkInlineHeaders checks the headers every inline answer with bytes
// carries.
func checkInlineHeaders(t *testing.T, rec *httptest.ResponseRecorder, name string) {
	t.Helper()
	h := rec.Header()
	for k, want := range map[string]string{
		"Content-Type":            "application/octet-stream",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "sandbox; default-src 'none'",
		"Content-Disposition":     contentDisposition(name),
		"Cache-Control":           "no-store",
		"Accept-Ranges":           "bytes",
		"ETag":                    `"` + testETag + `"`,
		"Content-Length":          strconv.Itoa(rec.Body.Len()),
	} {
		if got := h.Get(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
}

// With ?inline=1 (or true) the owner gets the bytes themselves, as a
// download no browser renders, and no presigned URL is made; inline wins
// over Accept: application/json.
func TestInlineServesTheBytes(t *testing.T) {
	for _, c := range []struct{ query, accept string }{{"1", ""}, {"true", ""}, {"1", "application/json"}} {
		f := inlineFixture(t, "line 1\nline 2\n", 0)
		rec := f.getInline(files+"logs/run.log?inline="+c.query, "alice", "Accept", c.accept)
		if rec.Code != http.StatusOK || rec.Body.String() != "line 1\nline 2\n" {
			t.Fatalf("inline=%s: %d %q, want 200 with the log", c.query, rec.Code, rec.Body)
		}
		checkInlineHeaders(t, rec, "run.log")
		if rec.Header().Get("Content-Range") != "" {
			t.Errorf("Content-Range %q on a whole object", rec.Header().Get("Content-Range"))
		}
		if len(f.objects.presign) != 0 {
			t.Errorf("presigned %v, want nothing", f.objects.presign)
		}
		if want := []string{runLog + " 0 14 " + testETag}; strings.Join(f.objects.reads, "|") != want[0] {
			t.Errorf("reads %v, want %v", f.objects.reads, want)
		}
	}
}

// The inline answer is named after the object, as the presigned downloads
// are (RFC 6266/8187).
func TestInlineContentDisposition(t *testing.T) {
	f := inlineFixture(t, "", 0)
	key := "v1/workflow-runs/" + runID + "/outputs/files/out dir/résumé \"1\".html"
	f.objects.keys[key] = true
	f.objects.content[key] = []byte("<script>alert(1)</script>")
	rec := f.getInline(files+"outputs/files/out%20dir/r%C3%A9sum%C3%A9%20%221%22.html?inline=1", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	checkInlineHeaders(t, rec, "résumé \"1\".html")
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, `attachment; filename="r_sum_ \"1\".html"; filename*=UTF-8''`) {
		t.Errorf("Content-Disposition %q", got)
	}
}

// inline=0 and inline=false keep the redirect; other values and repeated
// parameters are 400, before anything is read.
func TestInlineParameterValues(t *testing.T) {
	f := inlineFixture(t, "log", 0)
	for _, q := range []string{"0", "false"} {
		if rec := f.getInline(files+"logs/run.log?inline="+q, "alice"); rec.Code != http.StatusFound {
			t.Errorf("inline=%s: %d, want 302", q, rec.Code)
		}
	}
	for _, q := range []string{"inline=yes", "inline=", "inline", "inline=1&inline=1", "inline=TRUE",
		"inline=%zz", "inl%ine=1", "%69nline=1&inline=0"} {
		rec := f.getInline(files+"logs/run.log?"+q, "alice")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"status_code":400`) {
			t.Errorf("%s: %d %s, want 400 with a WES error", q, rec.Code, rec.Body)
		}
	}
	// checked before the caller and the run (documented)
	if rec := f.getInline("/ga4gh/wes/v1/runs/other-run/files/logs/run.log?inline=yes", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bad value, unknown run, unscoped: %d, want 400", rec.Code)
	}
	if len(f.objects.reads) != 0 {
		t.Errorf("reads %v, want none", f.objects.reads)
	}
}

// The inline mode keeps every check of the route: other callers, unscoped
// callers, missing objects, keys outside logs/ and outputs/ and deleted run
// data all answer 404 without reading.
func TestInlineKeepsTheChecks(t *testing.T) {
	f := inlineFixture(t, "log", 0)
	for _, c := range []struct{ path, owner string }{
		{files + "logs/run.log?inline=1", "mallory"},
		{files + "logs/run.log?inline=1", ""},
		{files + "logs/missing.log?inline=1", "alice"},
		{files + "request/run-request.json?inline=1", "alice"},
		{files + "work/snakemake/workspace/secret.txt?inline=1", "alice"},
		{files + "logs/../request/run-request.json?inline=1", "alice"},
		{"/ga4gh/wes/v1/runs/other-run/files/logs/run.log?inline=1", "alice"},
	} {
		if rec := f.getInline(c.path, c.owner); rec.Code != http.StatusNotFound {
			t.Errorf("%s as %q: %d, want 404", c.path, c.owner, rec.Code)
		}
	}
	f.runs.runs[runID].DataDeletedAt = &deletedAt
	if rec := f.getInline(files+"logs/run.log?inline=1", "alice"); rec.Code != http.StatusNotFound {
		t.Errorf("deleted data: %d, want 404", rec.Code)
	}
	if len(f.objects.reads) != 0 {
		t.Errorf("reads %v, want none", f.objects.reads)
	}
}

// Objects up to the cap are served, larger ones get 413 without being
// read.
func TestInlineCap(t *testing.T) {
	f := inlineFixture(t, "0123456789", 10)
	if rec := f.getInline(files+"logs/run.log?inline=1", "alice"); rec.Code != http.StatusOK || rec.Body.String() != "0123456789" {
		t.Fatalf("at the cap: %d %q, want 200", rec.Code, rec.Body)
	}
	f = inlineFixture(t, "0123456789A", 10)
	rec := f.getInline(files+"logs/run.log?inline=1", "alice")
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), `"status_code":413`) {
		t.Fatalf("above the cap: %d %s, want 413 with a WES error", rec.Code, rec.Body)
	}
	if rec.Header().Get("Content-Disposition") != "" || len(f.objects.reads) != 0 {
		t.Errorf("above the cap: headers %v, reads %v; want no file headers, no read", rec.Header(), f.objects.reads)
	}
	// a range within the cap of a larger object is served
	rec = f.getInline(files+"logs/run.log?inline=1", "alice", "Range", "bytes=-4")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "789A" {
		t.Errorf("tail of a large object: %d %q, want 206 789A", rec.Code, rec.Body)
	}
	// a range above the cap is not
	if rec := f.getInline(files+"logs/run.log?inline=1", "alice", "Range", "bytes=0-"); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("range above the cap: %d, want 413", rec.Code)
	}
}

// The default cap is 2 MiB.
func TestInlineDefaultCap(t *testing.T) {
	f := inlineFixture(t, strings.Repeat("x", int(DefaultInlineMaxBytes)+1), 0)
	if rec := f.getInline(files+"logs/run.log?inline=1", "alice"); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("2 MiB + 1: %d, want 413", rec.Code)
	}
	if f.server.InlineMaxBytes() != 2<<20 {
		t.Fatalf("default cap %d", f.server.InlineMaxBytes())
	}
}

// One byte range is served as 206 with Content-Range; several, malformed
// ones and other units get the whole object; ranges past the end get 416.
func TestInlineRange(t *testing.T) {
	const data = "0123456789"
	for _, c := range []struct {
		rng, ifRange string
		code         int
		body, cr     string
	}{
		{"bytes=2-4", "", 206, "234", "bytes 2-4/10"},
		{"bytes=7-", "", 206, "789", "bytes 7-9/10"},
		{"bytes=-3", "", 206, "789", "bytes 7-9/10"},
		{"bytes=-30", "", 206, data, "bytes 0-9/10"},
		{"bytes=8-100", "", 206, "89", "bytes 8-9/10"},
		{"BYTES = 0-0", "", 206, "0", "bytes 0-0/10"},
		{"bytes=0-1,4-5", "", 200, data, ""},
		{"bytes=5-2", "", 200, data, ""},
		{"bytes=a-", "", 200, data, ""},
		{"bytes=+1-2", "", 200, data, ""},
		{"bytes=0-99999999999999999999", "", 206, data, "bytes 0-9/10"},
		{"bytes=99999999999999999999-", "", 416, "", "bytes */10"},
		{"bytes=99999999999999999999-a", "", 200, data, ""},
		{"bytes=99999999999999999999-5", "", 200, data, ""},
		{"bytes=2-4", `"` + testETag + `"`, 206, "234", "bytes 2-4/10"},
		{"bytes=2-4", `W/"` + testETag + `"`, 200, data, ""},
		{"bytes=2-4", "Mon, 07 Dec 2026 10:00:00 GMT", 200, data, ""},
		{"items=0-1", "", 200, data, ""},
		{"bytes=2-4", `"other"`, 200, data, ""},
		{"bytes=10-", "", 416, "", "bytes */10"},
		{"bytes=-0", "", 416, "", "bytes */10"},
	} {
		f := inlineFixture(t, data, 0)
		header := []string{"Range", c.rng}
		if c.ifRange != "" {
			header = append(header, "If-Range", c.ifRange)
		}
		rec := f.getInline(files+"logs/run.log?inline=1", "alice", header...)
		if rec.Code != c.code || rec.Header().Get("Content-Range") != c.cr {
			t.Errorf("%q: %d Content-Range %q, want %d %q", c.rng, rec.Code, rec.Header().Get("Content-Range"), c.code, c.cr)
			continue
		}
		if c.code == 416 {
			if !strings.Contains(rec.Body.String(), `"status_code":416`) || len(f.objects.reads) != 0 {
				t.Errorf("%q: body %s, reads %v; want a WES error, no read", c.rng, rec.Body, f.objects.reads)
			}
			continue
		}
		if rec.Body.String() != c.body {
			t.Errorf("%q: body %q, want %q", c.rng, rec.Body, c.body)
		}
		checkInlineHeaders(t, rec, "run.log")
	}
}

// An empty object is served without a read; any range of it is 416.
func TestInlineEmptyObject(t *testing.T) {
	f := inlineFixture(t, "", 0)
	rec := f.getInline(files+"logs/run.log?inline=1", "alice")
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") != "0" || len(f.objects.reads) != 0 {
		t.Fatalf("%d %q %v, reads %v; want 200, empty, no read", rec.Code, rec.Body, rec.Header(), f.objects.reads)
	}
	if rec := f.getInline(files+"logs/run.log?inline=1", "alice", "Range", "bytes=-5"); rec.Code != http.StatusRequestedRangeNotSatisfiable ||
		rec.Header().Get("Content-Range") != "bytes */0" {
		t.Errorf("range of empty: %d %v, want 416 bytes */0", rec.Code, rec.Header())
	}
}

// failingReader fails the inline read at one step: "stat", "get" (the
// request), "read" (the body) or "short" (fewer bytes than asked).
type failingReader struct {
	*bucketObjects
	at string
}

func (f failingReader) Stat(ctx context.Context, bucket, key string) (objstore.ObjectInfo, error) {
	if f.at == "stat" {
		return objstore.ObjectInfo{}, errors.New("S3 down")
	}
	return f.bucketObjects.Stat(ctx, bucket, key)
}

func (f failingReader) GetRange(ctx context.Context, bucket, key string, offset, length int64, etag string) (io.ReadCloser, error) {
	switch f.at {
	case "get":
		return nil, errors.New("S3 down")
	case "read":
		return io.NopCloser(io.MultiReader(strings.NewReader("01"), errReader{})), nil
	case "short":
		return io.NopCloser(strings.NewReader("01")), nil
	case "long":
		return io.NopCloser(strings.NewReader("0123456789+")), nil
	}
	return f.bucketObjects.GetRange(ctx, bucket, key, offset, length, etag)
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) {
	return 0, errors.New("PreconditionFailed: object changed")
}

type readerAccess struct{ client runbucket.Client }

func (a readerAccess) Client(context.Context, string) (string, runbucket.Client, error) {
	return "conquest", a.client, nil
}

func (a readerAccess) PresignClient(context.Context, string) (string, runbucket.Client, error) {
	return "conquest", a.client, nil
}

// Store failures, and clients that can't read objects, are 502 with a WES
// error and none of the object's bytes.
func TestInlineStorageFailuresAre502(t *testing.T) {
	clients := map[string]func(*bucketObjects) runbucket.Client{
		"no reader": func(b *bucketObjects) runbucket.Client { return plainPresigner{b} },
	}
	for _, at := range []string{"stat", "get", "read", "short", "long"} {
		clients[at] = func(b *bucketObjects) runbucket.Client { return failingReader{b, at} }
	}
	for name, client := range clients {
		f := inlineFixture(t, "0123456789", 0)
		s, err := New(Config{}, f.runs, readerAccess{client(f.objects)}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		f.router.Get(RoutePattern, s.ServeHTTP)
		rec := f.getInline(files+"logs/run.log?inline=1", "alice")
		var body struct {
			Msg        string `json:"msg"`
			StatusCode int    `json:"status_code"`
		}
		err = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusBadGateway || err != nil || body.StatusCode != http.StatusBadGateway || body.Msg == "" ||
			rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Content-Disposition") != "" {
			t.Errorf("%s: %d %v %s, want 502 with a WES error only", name, rec.Code, rec.Header(), rec.Body)
		}
	}
}

// Inline answers in flight share a byte budget: a request that doesn't fit
// gets 503 with Retry-After, without a read; the budget is released after
// each answer.
func TestInlineBudget(t *testing.T) {
	f := inlineFixture(t, "0123456789", 0)
	f.server.inlineBudget = 15
	if !f.server.reserve("bob", 10) {
		t.Fatal("reserve 10 of 15")
	}
	rec := f.getInline(files+"logs/run.log?inline=1", "alice")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" ||
		!strings.Contains(rec.Body.String(), `"status_code":503`) || len(f.objects.reads) != 0 {
		t.Fatalf("budget used up: %d %v %s, reads %v; want 503 with Retry-After, no read", rec.Code, rec.Header(), rec.Body, f.objects.reads)
	}
	// a range that fits is served
	if rec := f.getInline(files+"logs/run.log?inline=1", "alice", "Range", "bytes=-5"); rec.Code != http.StatusPartialContent {
		t.Fatalf("range within the budget left: %d, want 206", rec.Code)
	}
	f.server.release("bob", 10)
	for i := 0; i < 3; i++ {
		if rec := f.getInline(files+"logs/run.log?inline=1", "alice"); rec.Code != http.StatusOK {
			t.Fatalf("request %d after release: %d, want 200", i, rec.Code)
		}
	}
	// failed reads give their bytes back too
	s, err := New(Config{}, f.runs, readerAccess{failingReader{f.objects, "get"}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	f.router.Get(RoutePattern, s.ServeHTTP)
	if rec := f.getInline(files+"logs/run.log?inline=1", "alice"); rec.Code != http.StatusBadGateway {
		t.Fatalf("failing read: %d", rec.Code)
	}
	if f.server.inlineHeld != 0 || s.inlineHeld != 0 || len(f.server.inlineByOwner) != 0 || len(s.inlineByOwner) != 0 {
		t.Fatalf("held %d and %d bytes after the answers, want 0", f.server.inlineHeld, s.inlineHeld)
	}
	if InlineOwnerShareBytes < MaxInlineMaxBytes || InlineBudgetBytes < InlineOwnerShareBytes {
		t.Fatalf("budget %d, owner share %d, largest cap %d: want budget >= share >= cap",
			InlineBudgetBytes, InlineOwnerShareBytes, MaxInlineMaxBytes)
	}
}

// One owner holds at most its share of the budget: others are still
// served.
func TestInlineOwnerShare(t *testing.T) {
	f := inlineFixture(t, "0123456789", 0)
	f.server.inlineShare = 12
	if !f.server.reserve("alice", 5) {
		t.Fatal("reserve 5 of alice's 12")
	}
	if rec := f.getInline(files+"logs/run.log?inline=1", "alice"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("alice above her share: %d, want 503", rec.Code)
	}
	if rec := f.getInline(files+"logs/run.log?inline=1", "alice", "Range", "bytes=-7"); rec.Code != http.StatusPartialContent {
		t.Fatalf("alice within her share: %d, want 206", rec.Code)
	}
	if !f.server.reserve("bob", 12) {
		t.Fatal("bob's share is his own")
	}
	f.server.release("alice", 5)
	f.server.release("bob", 12)
	if f.server.inlineHeld != 0 || len(f.server.inlineByOwner) != 0 {
		t.Fatalf("held %d %v after release", f.server.inlineHeld, f.server.inlineByOwner)
	}
}

// Several Range fields, or several If-Range fields, get the whole object.
func TestInlineSeveralRangeFields(t *testing.T) {
	f := inlineFixture(t, "0123456789", 0)
	for _, header := range [][]string{
		{"Range", "bytes=0-1", "Range", "bytes=4-5"},
		{"Range", "bytes=0-1", "If-Range", `"` + testETag + `"`, "If-Range", `"other"`},
	} {
		rec := f.getInline(files+"logs/run.log?inline=1", "alice", header...)
		if rec.Code != http.StatusOK || rec.Body.String() != "0123456789" {
			t.Errorf("%v: %d %q, want 200 with the whole object", header, rec.Code, rec.Body)
		}
	}
}

// Inline requests in flight are bounded whatever their size, before any
// store call: tiny ranges can't flood the store.
func TestInlineRequestLimit(t *testing.T) {
	f := inlineFixture(t, "0123456789", 0)
	f.server.inlineMaxRequests = 1
	if !f.server.enter() {
		t.Fatal("enter 1 of 1")
	}
	rec := f.getInline(files+"logs/run.log?inline=1", "alice", "Range", "bytes=0-0")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" || len(f.objects.reads) != 0 {
		t.Fatalf("limit reached: %d %v, reads %v; want 503, no read", rec.Code, rec.Header(), f.objects.reads)
	}
	f.server.leave()
	if rec := f.getInline(files+"logs/run.log?inline=1", "alice", "Range", "bytes=0-0"); rec.Code != http.StatusPartialContent {
		t.Fatalf("after leave: %d, want 206", rec.Code)
	}
	if f.server.inlineRequests != 0 {
		t.Fatalf("%d requests in flight after the answers", f.server.inlineRequests)
	}
}

// New refuses caps below 0 and above MaxInlineMaxBytes.
func TestNewRefusesBadInlineCap(t *testing.T) {
	f := newFixture(t, "conquest")
	for _, max := range []int64{-1, MaxInlineMaxBytes + 1} {
		if _, err := New(Config{InlineMaxBytes: max}, f.runs, access{f.objects}, nil); err == nil {
			t.Errorf("cap %d: no error", max)
		}
	}
	if s, err := New(Config{InlineMaxBytes: MaxInlineMaxBytes}, f.runs, access{f.objects}, nil); err != nil || s.InlineMaxBytes() != MaxInlineMaxBytes {
		t.Errorf("cap at the maximum: %v", err)
	}
}

// Through the real router, WES handler and CORS: a page on an allowed
// origin may send Range (preflight), and reads the bytes and the inline
// headers with the owner's token; no token is 401, another caller 404.
func TestInlineThroughTheRouterWithCORS(t *testing.T) {
	f := inlineFixture(t, "0123456789", 0)
	h := wes.NewHandler(nil)
	h.SetFiles(f.server)
	const origin = "https://portal.example.org"
	router := cors.Middleware([]string{origin}, api.PublicPathPrefixes)(
		api.NewRouterWithAuth(h, tes.NewHandler(nil, nil, nil, nil), bearerOwner))

	pre := httptest.NewRequest(http.MethodOptions, files+"logs/run.log?inline=1", nil)
	pre.Header.Set("Origin", origin)
	pre.Header.Set("Access-Control-Request-Method", "GET")
	pre.Header.Set("Access-Control-Request-Headers", "authorization,range")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, pre)
	if rec.Code != http.StatusNoContent || !strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "Range") {
		t.Fatalf("preflight: %d %v, want 204 allowing Range", rec.Code, rec.Header())
	}

	for _, c := range []struct {
		token string
		want  int
	}{{"", http.StatusUnauthorized}, {"mallory", http.StatusNotFound}, {"alice", http.StatusPartialContent}} {
		req := httptest.NewRequest(http.MethodGet, files+"logs/run.log?inline=1", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Range", "bytes=-4")
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("token %q: %d, want %d", c.token, rec.Code, c.want)
			continue
		}
		if c.want != http.StatusPartialContent {
			continue
		}
		if rec.Body.String() != "6789" || rec.Header().Get("Access-Control-Allow-Origin") != origin {
			t.Errorf("owner: %q %v", rec.Body, rec.Header())
		}
		expose := rec.Header().Get("Access-Control-Expose-Headers")
		for _, name := range []string{"Content-Range", "Content-Disposition", "ETag"} {
			if !strings.Contains(expose, name) {
				t.Errorf("Access-Control-Expose-Headers %q lacks %s", expose, name)
			}
		}
	}
}

func TestParseRange(t *testing.T) {
	for _, c := range []struct {
		header              string
		size                int64
		start, length       int64
		ranged, satisfiable bool
	}{
		{"bytes=0-0", 1, 0, 1, true, true},
		{"bytes=0-", 5, 0, 5, true, true},
		{" bytes = 1-3 ", 5, 1, 3, true, true},
		{"bytes=-2", 5, 3, 2, true, true},
		{"bytes=-9", 5, 0, 5, true, true},
		{"bytes=4-9", 5, 4, 1, true, true},
		{"bytes=5-", 5, 0, 0, true, false},
		{"bytes=5-6", 5, 0, 0, true, false},
		{"bytes=-0", 5, 0, 0, true, false},
		{"bytes=-1", 0, 0, 0, true, false},
		{"bytes=0-", 0, 0, 0, true, false},
		{"bytes=", 5, 0, 0, false, false},
		{"bytes=-", 5, 0, 0, false, false},
		{"bytes=1", 5, 0, 0, false, false},
		{"bytes=3-1", 5, 0, 0, false, false},
		{"bytes=0-1, 3-4", 5, 0, 0, false, false},
		{"bytes=-1-2", 5, 0, 0, false, false},
		{"bytes=1 -2", 5, 0, 0, false, false},
		{"bytes 0-1", 5, 0, 0, false, false},
		{"lines=0-1", 5, 0, 0, false, false},
		{"bytes=0x1-2", 5, 0, 0, false, false},
		{"bytes=99999999999999999999-", 5, 0, 0, true, false},
		{"bytes=99999999999999999999-99999999999999999999", 5, 0, 0, true, false},
		{"bytes=99999999999999999999-a", 5, 0, 0, false, false},
		{"bytes=99999999999999999999-3", 5, 0, 0, false, false},
		{"bytes=1-99999999999999999999", 5, 1, 4, true, true},
		{"bytes=-99999999999999999999", 5, 0, 0, false, false},
	} {
		start, length, ranged, satisfiable := parseRange(c.header, c.size)
		if start != c.start || length != c.length || ranged != c.ranged || satisfiable != c.satisfiable {
			t.Errorf("%q of %d: %d+%d %v %v, want %d+%d %v %v", c.header, c.size,
				start, length, ranged, satisfiable, c.start, c.length, c.ranged, c.satisfiable)
		}
	}
}
