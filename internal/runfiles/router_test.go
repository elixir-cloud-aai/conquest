package runfiles

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anuragxxd/conquest/internal/api"
	"github.com/anuragxxd/conquest/internal/api/tes"
	"github.com/anuragxxd/conquest/internal/api/wes"
	"github.com/anuragxxd/conquest/internal/ownership"
)

// The WES handler mounts the route at RoutePattern, and the path parser
// reads the same frame.
func TestRoutePatternIsTheWESRoute(t *testing.T) {
	if wes.FilesRoute != RoutePattern {
		t.Fatalf("wes.FilesRoute %q, RoutePattern %q", wes.FilesRoute, RoutePattern)
	}
	if want := runsPrefix + "{run_id}/" + filesSegment + "/*"; RoutePattern != want {
		t.Fatalf("RoutePattern %q, want %q", RoutePattern, want)
	}
}

// bearerOwner stands in for the token middleware: no token 401, else the
// token names the owner.
func bearerOwner(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || who == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(ownership.NewContext(r.Context(), ownership.Owner{ID: who})))
	})
}

// Through the real router and WES handler: no token 401, another caller
// 404, the owner 302 to the presigned object.
func TestThroughTheRouter(t *testing.T) {
	f := newFixture(t, "conquest")
	h := wes.NewHandler(nil)
	h.SetFiles(f.server)
	router := api.NewRouterWithAuth(h, tes.NewHandler(nil, nil, nil, nil), bearerOwner)
	for _, c := range []struct {
		token string
		want  int
	}{{"", http.StatusUnauthorized}, {"mallory", http.StatusNotFound}, {"alice", http.StatusFound}} {
		req := httptest.NewRequest(http.MethodGet, files+"logs/run.log", nil)
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("token %q: %d, want %d", c.token, rec.Code, c.want)
		}
		if c.want == http.StatusFound && rec.Header().Get("Location") != presigned("conquest/v1/workflow-runs/"+runID+"/logs/run.log").String() {
			t.Errorf("Location %q", rec.Header().Get("Location"))
		}
	}
}

// The route answers GET only: a HEAD redirect would fail at S3, as the
// presigned URLs are signed for GET.
func TestHeadIsNotAllowed(t *testing.T) {
	f := newFixture(t, "conquest")
	h := wes.NewHandler(nil)
	h.SetFiles(f.server)
	router := api.NewRouterWithAuth(h, tes.NewHandler(nil, nil, nil, nil), bearerOwner)
	req := httptest.NewRequest(http.MethodHead, files+"logs/run.log", nil)
	req.Header.Set("Authorization", "Bearer alice")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed || len(f.objects.presign) != 0 {
		t.Errorf("HEAD: %d, presigned %v; want 405, nothing", rec.Code, f.objects.presign)
	}
}
