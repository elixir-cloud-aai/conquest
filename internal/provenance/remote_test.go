package provenance

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/anuragxxd/conquest/internal/backend/remote"
)

// Against a stub TES over HTTP, through the remote backend: a record is
// stored, a 404 and a server error are noted; usage is stored too.
func TestAttachWithAStubTES(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ga4gh/tes/v1/tasks/JT1/provenance":
			_, _ = io.WriteString(w, record)
		case "/ga4gh/tes/v1/tasks/JT1/usage":
			_, _ = io.WriteString(w, usage)
		case "/ga4gh/tes/v1/tasks/BAD/provenance":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := remote.EndpointConfig{Name: "protes", URL: srv.URL + "/ga4gh/tes/v1", Auth: remote.AuthConfig{Type: remote.AuthNone}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ep := remote.New(cfg, "conquest-test", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	objs := &objects{put: map[string]string{}}
	a := New(Config{}, func(name string) (Endpoint, bool) { return ep, name == "protes" }, runs{}, objs,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.retryDelay = 0

	for ref, want := range map[string]string{
		"JT1":   "",
		"OTHER": "endpoint has no provenance for the task (HTTP 404)",
		"BAD":   "endpoint failed to give the provenance (HTTP 500)",
	} {
		task := remoteTask()
		task.BackendRef = ref
		st := ended(t, a, task)
		if got, _ := st.Details[DetailError].(string); got != want {
			t.Errorf("%s: error %q, want %q", ref, got, want)
		}
	}
	if objs.put["run-bucket/v1/workflow-runs/run-1/outputs/provenance/task-1/attempt-002.json"] != record ||
		objs.put["run-bucket/v1/workflow-runs/run-1/"+usageKey] != usage || len(objs.put) != 2 {
		t.Errorf("stored %v", objs.put)
	}
}
