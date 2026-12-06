package wes

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/anuragxxd/conquest/internal/adapter"
	"github.com/anuragxxd/conquest/internal/controller"
	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/runbucket"
	"github.com/anuragxxd/conquest/internal/runfiles"
	"github.com/anuragxxd/conquest/internal/storage"
)

// smkRun is Snakemake run a, complete, in its own bucket run-a.
type smkRun struct{ wesRunStoreStub }

func (smkRun) Get(_ context.Context, runID string) (*domain.Run, error) {
	return &domain.Run{RunID: runID, State: domain.StateComplete, WorkflowEngine: "snakemake",
		RunRootURI: "s3://run-" + runID + "/v1/workflow-runs/" + runID + "/"}, nil
}

// smkOutputs lists the Snakemake example's outputs and one key the
// run-files route can't serve.
type smkOutputs struct{ runbucket.Client }

func (smkOutputs) ListPrefix(_ context.Context, _, prefix string) ([]string, error) {
	return []string{prefix + "hello/world.txt", prefix + "bonjour/world.txt", prefix + "odd//key"}, nil
}

type smkBucket struct{}

func (smkBucket) Client(context.Context, string) (string, runbucket.Client, error) {
	return "run-a", smkOutputs{}, nil
}

// Through the WES handler: a Snakemake run's listed outputs are named by
// run-files URLs; keys the route can't serve aren't listed.
func TestListedOutputsAreNamedByFilesURLs(t *testing.T) {
	ctrl := controller.NewRunController(&smkRun{}, &tasksOfRun{}, &wesEventStoreStub{},
		storage.Layout{Bucket: "conquest", Version: "v1"}, adapter.NewRegistry(),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctrl.SetRunObjects(smkBucket{})
	ctrl.SetServableOutputs(runfiles.Servable)
	h := NewHandler(ctrl)
	h.SetFiles(&fakeFiles{})
	r := chi.NewRouter()
	h.Routes(r)

	var run RunLog
	getJSON(t, r, "/ga4gh/wes/v1/runs/a", &run)
	want := `{"bonjour/world.txt":"https://files/outputs/bonjour/world.txt","hello/world.txt":"https://files/outputs/hello/world.txt"}`
	if got := strings.TrimSpace(string(run.Outputs)); got != want {
		t.Errorf("outputs %s, want %s", got, want)
	}
}
