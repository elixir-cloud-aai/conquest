package remote

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProvenanceReadsTheRemoteRecord(t *testing.T) {
	t.Setenv("PROV_TEST_TOKEN", "tok")
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.EscapedPath(), r.Header.Get("Authorization")
		if r.URL.EscapedPath() == "/ga4gh/tes/v1/tasks/JT%2FX/provenance" {
			_, _ = w.Write([]byte(`{"task_id":"JT/X"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	cfg := EndpointConfig{Name: "gw", URL: srv.URL + "/ga4gh/tes/v1", Auth: AuthConfig{Type: AuthBearer, TokenEnv: "PROV_TEST_TOKEN"}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	b := New(cfg, "conquest-test", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	body, status, err := b.Provenance(context.Background(), "JT/X")
	if err != nil || status != http.StatusOK || string(body) != `{"task_id":"JT/X"}` {
		t.Fatalf("Provenance: %q, %d, %v", body, status, err)
	}
	if gotPath != "/ga4gh/tes/v1/tasks/JT%2FX/provenance" || gotAuth != "Bearer tok" {
		t.Errorf("request %s with %q", gotPath, gotAuth)
	}
	if _, status, err := b.Provenance(context.Background(), "other"); err != nil || status != http.StatusNotFound {
		t.Errorf("unknown task: %d, %v; want 404, nil", status, err)
	}
}

func TestUsageReadsTheRemoteRecord(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/ga4gh/tes/v1/tasks/JT%2FX/usage":
			_, _ = w.Write([]byte(`{"task_id":"JT/X"}`))
		case "/ga4gh/tes/v1/tasks/MOVED/usage":
			http.Redirect(w, r, "/ga4gh/tes/v1/tasks/JT%2FX/usage", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := EndpointConfig{Name: "gw", URL: srv.URL + "/ga4gh/tes/v1", Auth: AuthConfig{Type: AuthNone}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	b := New(cfg, "conquest-test", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if body, status, err := b.Usage(context.Background(), "JT/X"); err != nil || status != http.StatusOK || string(body) != `{"task_id":"JT/X"}` {
		t.Errorf("Usage: %q, %d, %v", body, status, err)
	}
	// redirects are not followed
	if _, status, err := b.Usage(context.Background(), "MOVED"); err != nil || status != http.StatusFound {
		t.Errorf("redirect: %d, %v; want 302, nil", status, err)
	}
}

func TestTaskURLIsTheEndpointsPublicTaskURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://tes.example.org/ga4gh/tes/v1":         "https://tes.example.org/ga4gh/tes/v1/tasks/A%2FB",
		"https://tes.example.org/ga4gh/tes/v1/":        "https://tes.example.org/ga4gh/tes/v1/tasks/A%2FB",
		"https://tes.example.org/ga4gh/tes/v1?key=x#f": "https://tes.example.org/ga4gh/tes/v1/tasks/A%2FB",
	} {
		cfg := EndpointConfig{Name: "gw", URL: raw, Auth: AuthConfig{Type: AuthNone}}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got := New(cfg, "c", nil, slog.New(slog.NewTextHandler(io.Discard, nil))).TaskURL("A/B"); got != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
}
