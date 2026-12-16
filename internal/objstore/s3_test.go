package objstore

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeS3 serves ListObjectsV2 and DeleteObjects for one bucket.
type fakeS3 struct {
	mu        sync.Mutex
	keys      []string
	requests  int
	listFails bool
	failKey   string // DeleteObjects reports an error for this key
	deleted   []string
	maxKeys   []string          // max-keys of each list request
	objects   map[string]string // bucket bkt's objects (Stat, GetRange)
	gets      []string          // "Range If-Match" of each object GET
}

// objectETag is the ETag of every object of fakeS3.
const objectETag = "abc123"

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodGet && q.Get("list-type") == "2":
		if f.listFails {
			// not retried, unlike 5xx
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `<Error><Code>AccessDenied</Code><Message>no</Message></Error>`)
			return
		}
		f.maxKeys = append(f.maxKeys, q.Get("max-keys"))
		prefix := q.Get("prefix")
		var b strings.Builder
		b.WriteString(`<ListBucketResult><Name>b</Name><IsTruncated>false</IsTruncated>`)
		for _, k := range f.keys {
			if strings.HasPrefix(k, prefix) {
				fmt.Fprintf(&b, `<Contents><Key>%s</Key><Size>1</Size></Contents>`, k)
			}
		}
		b.WriteString(`</ListBucketResult>`)
		fmt.Fprint(w, b.String())
	case r.Method == http.MethodPost && q.Has("delete"):
		var req struct {
			Objects []struct{ Key string } `xml:"Object"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = xml.Unmarshal(body, &req)
		var b strings.Builder
		b.WriteString(`<DeleteResult>`)
		for _, o := range req.Objects {
			if o.Key == f.failKey {
				fmt.Fprintf(&b, `<Error><Key>%s</Key><Code>AccessDenied</Code><Message>no</Message></Error>`, o.Key)
				continue
			}
			f.deleted = append(f.deleted, o.Key)
			fmt.Fprintf(&b, `<Deleted><Key>%s</Key></Deleted>`, o.Key)
		}
		b.WriteString(`</DeleteResult>`)
		fmt.Fprint(w, b.String())
	case r.Method == http.MethodHead || r.Method == http.MethodGet:
		data, ok := f.objects[strings.TrimPrefix(r.URL.Path, "/bkt/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			if r.Method == http.MethodGet {
				fmt.Fprint(w, `<Error><Code>NoSuchKey</Code><Message>no</Message></Error>`)
			}
			return
		}
		w.Header().Set("ETag", `"`+objectETag+`"`)
		w.Header().Set("Last-Modified", "Mon, 07 Dec 2026 10:00:00 GMT")
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			return
		}
		f.gets = append(f.gets, r.Header.Get("Range")+" "+r.Header.Get("If-Match"))
		if m := r.Header.Get("If-Match"); m != "" && m != `"`+objectETag+`"` {
			w.WriteHeader(http.StatusPreconditionFailed)
			fmt.Fprint(w, `<Error><Code>PreconditionFailed</Code><Message>changed</Message></Error>`)
			return
		}
		var first, last int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &first, &last); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, last, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		fmt.Fprint(w, data[first:last+1])
	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
}

func fakeClient(t *testing.T, f *fakeS3) *S3Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := NewS3Client(S3Config{Endpoint: strings.TrimPrefix(srv.URL, "http://"), AccessKey: "k", SecretKey: "s", Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDeletePrefix_DeletesOnlyTheKeysBelowThePrefix(t *testing.T) {
	f := &fakeS3{keys: []string{"v1/workflow-runs/a/x", "v1/workflow-runs/a/y/z", "v1/workflow-runs/a2/x", "other"}}
	if err := fakeClient(t, f).DeletePrefix(context.Background(), "bkt", "v1/workflow-runs/a/"); err != nil {
		t.Fatalf("DeletePrefix: %v", err)
	}
	if len(f.deleted) != 2 || f.deleted[0] != "v1/workflow-runs/a/x" || f.deleted[1] != "v1/workflow-runs/a/y/z" {
		t.Fatalf("deleted %v", f.deleted)
	}
}

func TestDeletePrefix_RefusesAnEmptyPrefixWithoutARequest(t *testing.T) {
	f := &fakeS3{keys: []string{"x"}}
	if err := fakeClient(t, f).DeletePrefix(context.Background(), "bkt", ""); err == nil {
		t.Fatal("empty prefix accepted: it would empty the bucket")
	}
	if f.requests != 0 {
		t.Fatalf("%d requests sent", f.requests)
	}
}

func TestDeletePrefix_ReportsListErrors(t *testing.T) {
	f := &fakeS3{keys: []string{"p/x"}, listFails: true}
	if err := fakeClient(t, f).DeletePrefix(context.Background(), "bkt", "p/"); err == nil {
		t.Fatal("list error hidden")
	}
}

func TestDeletePrefix_ReportsDeleteErrors(t *testing.T) {
	f := &fakeS3{keys: []string{"p/x", "p/y"}, failKey: "p/x"}
	err := fakeClient(t, f).DeletePrefix(context.Background(), "bkt", "p/")
	if err == nil || !strings.Contains(err.Error(), "p/x") {
		t.Fatalf("err = %v, want the failed key named", err)
	}
}

func TestDeletePrefix_StopsWithTheContext(t *testing.T) {
	f := &fakeS3{keys: []string{"p/x"}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := fakeClient(t, f).DeletePrefix(ctx, "bkt", "p/"); err == nil {
		t.Fatal("cancelled context: want an error")
	}
	if len(f.deleted) != 0 {
		t.Fatalf("deleted %v after cancel", f.deleted)
	}
}

func TestListPrefixMax_StopsAtMax(t *testing.T) {
	f := &fakeS3{keys: []string{"p/a", "p/b", "p/c", "q/d"}}
	c := fakeClient(t, f)
	for _, tc := range []struct {
		limit int
		keys  string
		more  bool
	}{{2, "p/a,p/b", true}, {3, "p/a,p/b,p/c", false}, {5, "p/a,p/b,p/c", false}, {1000, "p/a,p/b,p/c", false}} {
		keys, more, err := c.ListPrefixMax(context.Background(), "bkt", "p/", tc.limit, nil)
		if err != nil || strings.Join(keys, ",") != tc.keys || more != tc.more {
			t.Errorf("limit %d: %v %v %v, want %s %v", tc.limit, keys, more, err, tc.keys, tc.more)
		}
	}
	// limit+1 per page, never above S3's 1000
	if strings.Join(f.maxKeys, ",") != "3,4,6,1000" {
		t.Errorf("max-keys asked %v, want max+1 each", f.maxKeys)
	}
	f.listFails = true
	if _, _, err := c.ListPrefixMax(context.Background(), "bkt", "p/", 2, nil); err == nil {
		t.Error("list fails: no error")
	}
}

// Skipped keys don't use up the limit, but the listing stays bounded.
func TestListPrefixMax_Skips(t *testing.T) {
	skip := func(key string) bool { return strings.HasPrefix(key, "p/r/") }
	f := &fakeS3{keys: []string{"p/a", "p/r/1", "p/r/2", "p/r/3", "p/z"}}
	keys, more, err := fakeClient(t, f).ListPrefixMax(context.Background(), "bkt", "p/", 2, skip)
	if err != nil || more || strings.Join(keys, ",") != "p/a,p/z" {
		t.Errorf("%v %v %v, want p/a,p/z", keys, more, err)
	}
	f = &fakeS3{keys: []string{"p/a"}}
	for i := range 2 * scanFactor {
		f.keys = append(f.keys, fmt.Sprintf("p/r/%03d", i))
	}
	f.keys = append(f.keys, "p/z")
	keys, more, err = fakeClient(t, f).ListPrefixMax(context.Background(), "bkt", "p/", 2, skip)
	if err != nil || !more || strings.Join(keys, ",") != "p/a" {
		t.Errorf("too many skipped keys: %v %v %v, want p/a and more", keys, more, err)
	}
}

// PresignGet signs the response overrides into the URL: the store answers
// with them, and nobody can change them without breaking the signature.
func TestPresignGet_SignsResponseOverrides(t *testing.T) {
	c, err := NewS3Client(S3Config{Endpoint: "s3.example.org", AccessKey: "k", SecretKey: "s", Region: "us-east-1", UseSSL: true})
	if err != nil {
		t.Fatal(err)
	}
	params := url.Values{}
	params.Set("response-content-disposition", `attachment; filename="report.html"`)
	params.Set("response-content-type", "application/octet-stream")
	u, err := c.PresignGet(context.Background(), "bkt", "runs/r/outputs/report.html", 5*time.Minute, params)
	if err != nil {
		t.Fatalf("PresignGet: %v", err)
	}
	q := u.Query()
	if q.Get("response-content-disposition") != `attachment; filename="report.html"` ||
		q.Get("response-content-type") != "application/octet-stream" {
		t.Errorf("query %v: want both overrides", q)
	}
	if q.Get("X-Amz-Signature") == "" || q.Get("X-Amz-Expires") != "300" || u.Host != "s3.example.org" ||
		u.Path != "/bkt/runs/r/outputs/report.html" {
		t.Errorf("URL %s: want a signed GET of the object for 300 s", u)
	}
	// Sign both URLs within the same X-Amz-Date second, so only the
	// overrides can make the signatures differ.
	for try := 0; ; try++ {
		with, err := c.PresignGet(context.Background(), "bkt", "runs/r/outputs/report.html", 5*time.Minute, params)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := c.PresignGet(context.Background(), "bkt", "runs/r/outputs/report.html", 5*time.Minute, nil)
		if err != nil {
			t.Fatal(err)
		}
		wq, pq := with.Query(), plain.Query()
		if wq.Get("X-Amz-Date") != pq.Get("X-Amz-Date") {
			if try < 5 {
				continue
			}
			t.Fatal("could not sign twice within one second")
		}
		if pq.Get("X-Amz-Signature") == wq.Get("X-Amz-Signature") {
			t.Error("the overrides don't change the signature: they aren't signed")
		}
		break
	}
}

// Stat gives an object's size and ETag; a missing object is
// ErrObjectNotFound.
func TestStat(t *testing.T) {
	f := &fakeS3{objects: map[string]string{"runs/r/logs/run.log": "0123456789"}}
	c := fakeClient(t, f)
	info, err := c.Stat(context.Background(), "bkt", "runs/r/logs/run.log")
	if err != nil || info.Size != 10 || info.ETag != objectETag {
		t.Fatalf("Stat: %+v, %v; want 10 bytes, ETag %s", info, err, objectETag)
	}
	if _, err := c.Stat(context.Background(), "bkt", "runs/r/logs/missing.log"); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("missing: %v, want ErrObjectNotFound", err)
	}
}

// GetRange asks for exactly the bytes, and only of the version with the
// ETag; a changed object fails.
func TestGetRange(t *testing.T) {
	f := &fakeS3{objects: map[string]string{"runs/r/logs/run.log": "0123456789"}}
	c := fakeClient(t, f)
	read := func(offset, length int64, etag string) (string, error) {
		rc, err := c.GetRange(context.Background(), "bkt", "runs/r/logs/run.log", offset, length, etag)
		if err != nil {
			return "", err
		}
		defer rc.Close()
		b, err := io.ReadAll(rc)
		return string(b), err
	}
	if got, err := read(0, 1, objectETag); err != nil || got != "0" {
		t.Fatalf("first byte: %q, %v", got, err)
	}
	if got, err := read(6, 4, ""); err != nil || got != "6789" {
		t.Fatalf("tail: %q, %v", got, err)
	}
	if _, err := read(2, 3, "other"); err == nil {
		t.Fatal("changed object: no error")
	}
	want := []string{`bytes=0-0 "` + objectETag + `"`, "bytes=6-9 ", `bytes=2-4 "other"`}
	if strings.Join(f.gets, "|") != strings.Join(want, "|") {
		t.Errorf("GETs %q, want %q", f.gets, want)
	}
	for _, bad := range [][2]int64{{-1, 1}, {0, 0}, {0, -1}} {
		if _, err := c.GetRange(context.Background(), "bkt", "k", bad[0], bad[1], ""); err == nil {
			t.Errorf("offset %d length %d: no error", bad[0], bad[1])
		}
	}
}
