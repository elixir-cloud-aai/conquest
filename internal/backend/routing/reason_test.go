package routing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/backend/remote"
	"github.com/anuragxxd/conquest/internal/domain"
)

func TestAllRemoteCandidatesRefusingSaysWhyToTheOwner(t *testing.T) {
	cfg := testConfig(func(c *Config) {
		c.Routing.Rules = []Rule{{Name: "remote-only", Backends: []string{"tesk-b", "funnel-a"}, NoLocalFallback: true}}
	})
	tesk := &fakeBackend{name: "tesk-b", submitErr: &remote.SubmitError{Endpoint: "tesk-b", Refused: true, Status: 403,
		Err: errors.New("HTTP 403: token for https://idp.internal")}}
	funnel := &fakeBackend{name: "funnel-a", submitErr: &remote.SubmitError{Endpoint: "funnel-a", Refused: true,
		Err: errors.New("dial tcp 10.0.0.7:8000: connection refused")}}
	payload, _ := json.Marshal(map[string]any{"tags": map[string]string{DataClassTag: "public"}})
	runs := fakeRuns{"r1": {RunID: "r1", WorkflowEngine: "nextflow", RequestPayload: payload}}
	b := newBackend(cfg, &fakeBackend{name: "local"}, map[string]backend.TaskBackend{"tesk-b": tesk, "funnel-a": funnel},
		runs, "conquest", slog.New(slog.NewTextHandler(io.Discard, nil)))

	err := b.Submit(context.Background(), taskWith(nfTask))

	if !backend.IsRetryable(err) {
		t.Fatalf("err = %v, want retryable", err)
	}
	want := "no backend accepted the task: endpoint tesk-b refused: HTTP 403; endpoint funnel-a not reached"
	if got := backend.OwnerReason(err); got != want {
		t.Fatalf("owner reason = %q, want %q", got, want)
	}
}

func TestNoBackendLeftSaysWhyToTheOwner(t *testing.T) {
	cfg := testConfig(func(c *Config) {
		c.Routing.Rules = []Rule{{Name: "remote-only", Backends: []string{"funnel-a"}, NoLocalFallback: true}}
	})
	run := runInfo{Tags: map[string]string{DataClassTag: "restricted"}}

	_, err := newRouter(cfg, "conquest").decide(taskWith(nfTask), run, time.Now())

	want := "rule remote-only allows no backend for this task and forbids running it locally"
	if got := backend.OwnerReason(err); got != want {
		t.Fatalf("owner reason = %q, want %q", got, want)
	}
}

func TestRemovedEndpointSaysWhyToTheOwner(t *testing.T) {
	b, _, _, _ := setup(t, nil)

	st, err := b.Refresh(context.Background(), &domain.Task{TaskID: "t1", BackendName: "gone", BackendRef: "x"})

	if err != nil || st.FailureReason != `endpoint "gone" is no longer configured` {
		t.Fatalf("status = %+v, err = %v", st, err)
	}
}
