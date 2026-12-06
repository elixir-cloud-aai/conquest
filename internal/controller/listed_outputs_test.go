package controller

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/runbucket"
)

// listingClient lists keys of one bucket.
type listingClient struct {
	artifactStoreStub
	keys   []string
	err    error
	listed []string // "bucket/prefix"
}

func (c *listingClient) ListPrefix(_ context.Context, bucket, prefix string) ([]string, error) {
	c.listed = append(c.listed, bucket+"/"+prefix)
	if c.err != nil {
		return nil, c.err
	}
	var keys []string
	for _, k := range c.keys {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

func (*listingClient) Presign(context.Context, string, string, string, time.Duration) (*url.URL, error) {
	return nil, errors.New("not used")
}

type listingObjects struct{ client *listingClient }

func (o listingObjects) Client(context.Context, string) (string, runbucket.Client, error) {
	return "run-a", o.client, nil
}

const outputsOfA = "v1/workflow-runs/a/outputs/"

func listingController(run *domain.Run, client *listingClient) *RunController {
	ctrl := runObjectsController(&runStoreStub{getRun: run})
	ctrl.SetRunObjects(listingObjects{client})
	return ctrl
}

func finishedRun(engine string) *domain.Run {
	return &domain.Run{RunID: "a", WorkflowEngine: engine, State: domain.StateComplete,
		RunRootURI: "s3://run-a/v1/workflow-runs/a/"}
}

// A finished Snakemake or Nextflow run lists the objects below its outputs
// prefix as outputs: relative path -> object URI (WES responses turn these
// into run-files URLs).
func TestGetRun_ListsOutputsOfNextflowAndSnakemakeRuns(t *testing.T) {
	for _, engine := range []string{"snakemake", "nextflow"} {
		client := &listingClient{keys: []string{
			outputsOfA + "hello/world.txt",
			outputsOfA + "bonjour/world.txt",
			outputsOfA + "empty-dir/", // a directory marker
			outputsOfA + "provenance/t1/attempt-001.json",
			"v1/workflow-runs/a/logs/run.log",
		}}
		result, err := listingController(finishedRun(engine), client).GetRun(context.Background(), "a")
		if err != nil {
			t.Fatal(err)
		}
		want := `{"bonjour/world.txt":"s3://run-a/` + outputsOfA + `bonjour/world.txt",` +
			`"hello/world.txt":"s3://run-a/` + outputsOfA + `hello/world.txt"}`
		if string(result.Outputs) != want {
			t.Errorf("%s: outputs %s, want %s", engine, result.Outputs, want)
		}
		if len(client.listed) != 1 || client.listed[0] != "run-a/"+outputsOfA {
			t.Errorf("%s: listed %v", engine, client.listed)
		}
	}
}

// Nothing is listed for runs that haven't ended, whose data is gone, or
// that are WDL runs (they keep their workflow outputs); a failed or empty
// listing gives no outputs and no error.
func TestGetRun_ListsNoOutputsOtherwise(t *testing.T) {
	deleted := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	running := finishedRun("snakemake")
	running.State = domain.StateRunning
	gone := finishedRun("snakemake")
	gone.DataDeletedAt = &deleted
	for name, tc := range map[string]struct {
		run      *domain.Run
		client   *listingClient
		wantList int
	}{
		"running":       {running, &listingClient{keys: []string{outputsOfA + "x"}}, 0},
		"data deleted":  {gone, &listingClient{keys: []string{outputsOfA + "x"}}, 0},
		"wdl":           {finishedRun("wdl"), &listingClient{keys: []string{outputsOfA + "x"}}, 0},
		"listing fails": {finishedRun("snakemake"), &listingClient{err: errors.New("S3 down")}, 1},
		"empty":         {finishedRun("nextflow"), &listingClient{keys: []string{outputsOfA}}, 1},
	} {
		result, err := listingController(tc.run, tc.client).GetRun(context.Background(), "a")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if result.Outputs != nil || len(tc.client.listed) != tc.wantList {
			t.Errorf("%s: outputs %s, listed %v", name, result.Outputs, tc.client.listed)
		}
	}
}

// Listed outputs are capped; the cap keeps the first keys in order.
func TestGetRun_CapsListedOutputs(t *testing.T) {
	old := maxListedOutputs
	maxListedOutputs = 2
	t.Cleanup(func() { maxListedOutputs = old })
	client := &listingClient{keys: []string{outputsOfA + "c", outputsOfA + "a", outputsOfA + "b"}}
	result, err := listingController(finishedRun("snakemake"), client).GetRun(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"a":"s3://run-a/` + outputsOfA + `a","b":"s3://run-a/` + outputsOfA + `b"}`; string(result.Outputs) != want {
		t.Errorf("outputs %s, want %s", result.Outputs, want)
	}
}
