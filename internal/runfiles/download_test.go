package runfiles

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/anuragxxd/conquest/internal/objstore"
	"github.com/anuragxxd/conquest/internal/ownership"
	"github.com/anuragxxd/conquest/internal/runbucket"
)

// The production client presigns downloads; without it every run file
// would answer 502.
var _ downloadPresigner = (*objstore.S3Client)(nil)

// Both modes sign the URL so that the object store sends the file as a
// download: never rendered on the store's origin (generic-issues#202).
func TestPresignedURLsDownloadInBothModes(t *testing.T) {
	for _, accept := range []string{"", "application/json"} {
		f := newFixture(t, "conquest")
		rec := f.getAccept(files+"outputs/files/out%20dir/result%20%231.txt", "alice", accept)
		if rec.Code != http.StatusFound && rec.Code != http.StatusOK {
			t.Fatalf("Accept %q: %d %s", accept, rec.Code, rec.Body)
		}
		want := presigned("conquest/v1/workflow-runs/" + runID + "/outputs/files/out dir/result #1.txt").String()
		if got := rec.Header().Get("Location"); accept == "" && got != want {
			t.Errorf("redirect to %q, want the URL PresignGet gave, %q", got, want)
		}
		if accept != "" && !strings.Contains(rec.Body.String(), strconv.Quote(want)[1:len(strconv.Quote(want))-1]) {
			t.Errorf("JSON %s, want the URL PresignGet gave, %q", rec.Body, want)
		}
		if len(f.objects.params) != 1 {
			t.Fatalf("Accept %q: %d presigned URLs, want 1", accept, len(f.objects.params))
		}
		p := f.objects.params[0]
		if got, want := p.Get("response-content-disposition"), `attachment; filename="result #1.txt"`; got != want {
			t.Errorf("Accept %q: content disposition %q, want %q", accept, got, want)
		}
		if got := p.Get("response-content-type"); got != "application/octet-stream" {
			t.Errorf("Accept %q: content type %q, want application/octet-stream", accept, got)
		}
		if len(p) != 2 {
			t.Errorf("Accept %q: overrides %v, want exactly disposition and type", accept, p)
		}
	}
}

// An HTML output is a download too, whatever its stored type.
func TestHTMLOutputIsADownload(t *testing.T) {
	f := newFixture(t, "conquest")
	f.objects.keys["v1/workflow-runs/"+runID+"/outputs/report.html"] = true
	if rec := f.get(files+"outputs/report.html", "alice"); rec.Code != http.StatusFound {
		t.Fatalf("GET report.html: %d", rec.Code)
	}
	p := f.objects.params[0]
	if p.Get("response-content-disposition") != `attachment; filename="report.html"` ||
		p.Get("response-content-type") != "application/octet-stream" {
		t.Errorf("overrides %v, want an octet-stream attachment", p)
	}
}

func TestContentDisposition(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"result.txt", `attachment; filename="result.txt"`},
		{"result #1.txt", `attachment; filename="result #1.txt"`},
		{`a"b\c.txt`, `attachment; filename="a\"b\\c.txt"`},
		{"résumé.html", `attachment; filename="r_sum_.html"; filename*=UTF-8''r%C3%A9sum%C3%A9.html`},
		{"tab\there.txt", `attachment; filename="tab_here.txt"; filename*=UTF-8''tab%09here.txt`},
		{"a;b=c%d'e.txt", `attachment; filename="a;b=c%d'e.txt"`},
		{"", `attachment; filename="download"`},
		{"\xff.bin", `attachment; filename="_.bin"`},
		{"a\r\nSet-Cookie: x=1", `attachment; filename="a__Set-Cookie: x=1"; filename*=UTF-8''a%0D%0ASet-Cookie%3A%20x%3D1`},
		{"del\x7f.txt", `attachment; filename="del_.txt"; filename*=UTF-8''del%7F.txt`},
		{"..", `attachment; filename=".."`},
		{strings.Repeat("a", 300) + ".html", `attachment; filename="` + strings.Repeat("a", 195) + `.html"`},
		{strings.Repeat("a", 300) + "." + strings.Repeat("x", 20), `attachment; filename="` + strings.Repeat("a", 200) + `"`},
		{strings.Repeat("é", 300), `attachment; filename="` + strings.Repeat("_", 200) + `"; filename*=UTF-8''` + strings.Repeat("%C3%A9", 200)},
	} {
		if got := contentDisposition(c.name); got != c.want {
			t.Errorf("contentDisposition(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

// plainPresigner can only presign without response overrides. Its plain
// Presign succeeds, so a handler falling back to it would hand out a URL.
type plainPresigner struct{ runbucket.Client }

func (plainPresigner) Presign(_ context.Context, _, bucket, key string, _ time.Duration) (*url.URL, error) {
	return presigned(bucket + "/" + key), nil
}

type plainAccess struct{ objects *bucketObjects }

func (a plainAccess) Client(context.Context, string) (string, runbucket.Client, error) {
	return a.objects.bucket, a.objects, nil
}

func (a plainAccess) PresignClient(context.Context, string) (string, runbucket.Client, error) {
	return a.objects.bucket, plainPresigner{a.objects}, nil
}

// A store client that can't sign the overrides fails closed: no URL that a
// browser would render.
func TestPresignerWithoutOverridesIs502(t *testing.T) {
	f := newFixture(t, "conquest")
	s, err := New(Config{}, f.runs, plainAccess{f.objects}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Get(RoutePattern, s.ServeHTTP)
	for _, accept := range []string{"", "application/json"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, files+"logs/run.log", nil)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		r.ServeHTTP(rec, req.WithContext(ownership.NewContext(req.Context(), ownership.Owner{ID: "alice"})))
		if rec.Code != http.StatusBadGateway || rec.Header().Get("Location") != "" {
			t.Errorf("Accept %q: %d, Location %q; want 502 without a URL", accept, rec.Code, rec.Header().Get("Location"))
		}
		if body := rec.Body.String(); strings.Contains(body, "://") || strings.Contains(body, "logs/run.log") {
			t.Errorf("Accept %q: body %q names a URL or the object", accept, body)
		}
	}
}
