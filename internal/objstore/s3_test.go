package objstore

import (
	"context"
	"encoding/xml"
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
	maxKeys   []string // max-keys of each list request
}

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
		keys, more, err := c.ListPrefixMax(context.Background(), "bkt", "p/", tc.limit)
		if err != nil || strings.Join(keys, ",") != tc.keys || more != tc.more {
			t.Errorf("limit %d: %v %v %v, want %s %v", tc.limit, keys, more, err, tc.keys, tc.more)
		}
	}
	// limit+1 per page, never above S3's 1000
	if strings.Join(f.maxKeys, ",") != "3,4,6,1000" {
		t.Errorf("max-keys asked %v, want max+1 each", f.maxKeys)
	}
	f.listFails = true
	if _, _, err := c.ListPrefixMax(context.Background(), "bkt", "p/", 2); err == nil {
		t.Error("list fails: no error")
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
