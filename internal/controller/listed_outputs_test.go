package controller

import (
	"context"
	"errors"
	"net/url"
	"slices"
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
			outputsOfA + "usage/t1/attempt-001.json",
			outputsOfA + "usage/report.json", // a workflow's own usage/
			"v1/workflow-runs/a/logs/run.log",
		}}
		result, err := listingController(finishedRun(engine), client).GetRun(context.Background(), "a")
		if err != nil {
			t.Fatal(err)
		}
		want := `{"bonjour/world.txt":"s3://run-a/` + outputsOfA + `bonjour/world.txt",` +
			`"hello/world.txt":"s3://run-a/` + outputsOfA + `hello/world.txt",` +
			`"usage/report.json":"s3://run-a/` + outputsOfA + `usage/report.json"}`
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

// maxListingClient lists through ListPrefixMax, as the S3 client does.
type maxListingClient struct {
	listingClient
	max []int
}

func (c *maxListingClient) ListPrefixMax(ctx context.Context, bucket, prefix string, max int, skip func(string) bool) ([]string, bool, error) {
	c.max = append(c.max, max)
	keys, err := c.listingClient.ListPrefix(ctx, bucket, prefix)
	keys = slices.DeleteFunc(keys, skip)
	if len(keys) > max {
		return keys[:max], true, err
	}
	return keys, false, err
}

func (c *maxListingClient) Presign(context.Context, string, string, string, time.Duration) (*url.URL, error) {
	return nil, errors.New("not used")
}

type maxListingObjects struct{ client *maxListingClient }

func (o maxListingObjects) Client(context.Context, string) (string, runbucket.Client, error) {
	return "run-a", o.client, nil
}

// A store that can stop listing is asked for no more than the cap, which
// task records don't use up.
func TestGetRun_ListsNoMoreThanTheCap(t *testing.T) {
	old := maxListedOutputs
	maxListedOutputs = 2
	t.Cleanup(func() { maxListedOutputs = old })
	client := &maxListingClient{listingClient: listingClient{keys: []string{
		outputsOfA + "a", outputsOfA + "provenance/t1/attempt-001.json", outputsOfA + "usage/t1/attempt-001.json",
		outputsOfA + "vcf", outputsOfA + "z",
	}}}
	ctrl := runObjectsController(&runStoreStub{getRun: finishedRun("snakemake")})
	ctrl.SetRunObjects(maxListingObjects{client})
	result, err := ctrl.GetRun(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	if len(client.max) != 1 || client.max[0] != 2 || len(client.listed) != 1 {
		t.Errorf("asked max %v, listed %v", client.max, client.listed)
	}
	if want := `{"a":"s3://run-a/` + outputsOfA + `a","vcf":"s3://run-a/` + outputsOfA + `vcf"}`; string(result.Outputs) != want {
		t.Errorf("outputs %s, want %s", result.Outputs, want)
	}
}

// With SetServableOutputs, keys the filter refuses aren't listed; it gets
// keys relative to the run's root.
func TestGetRun_ListsOnlyServableOutputs(t *testing.T) {
	client := &listingClient{keys: []string{outputsOfA + "ok.txt", outputsOfA + "odd//key"}}
	ctrl := listingController(finishedRun("snakemake"), client)
	var asked []string
	ctrl.SetServableOutputs(func(rel string) bool {
		asked = append(asked, rel)
		return !strings.Contains(rel, "//")
	})
	result, err := ctrl.GetRun(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"ok.txt":"s3://run-a/` + outputsOfA + `ok.txt"}`; string(result.Outputs) != want {
		t.Errorf("outputs %s, want %s", result.Outputs, want)
	}
	if strings.Join(asked, ",") != "outputs/odd//key,outputs/ok.txt" {
		t.Errorf("filter asked %v", asked)
	}
}

// Without per-run clients, the shared store lists the run's prefix in the
// bucket of its root.
func TestGetRun_ListsOutputsWithTheSharedStore(t *testing.T) {
	ctrl := runObjectsController(&runStoreStub{getRun: finishedRun("nextflow")})
	store := &sharedListing{listingClient{keys: []string{outputsOfA + "x.txt"}}}
	ctrl.SetArtifactStore(store)
	result, err := ctrl.GetRun(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"x.txt":"s3://run-a/` + outputsOfA + `x.txt"}`; string(result.Outputs) != want {
		t.Errorf("outputs %s, want %s", result.Outputs, want)
	}
	if len(store.listed) != 1 || store.listed[0] != "run-a/"+outputsOfA {
		t.Errorf("listed %v", store.listed)
	}
}

// sharedListing is the shared artifact store (no Presign needed).
type sharedListing struct{ listingClient }

// A run whose client can't be had lists nothing and fails nothing.
func TestGetRun_ListsNoOutputsWithoutTheRunsClient(t *testing.T) {
	ctrl := runObjectsController(&runStoreStub{getRun: finishedRun("snakemake")})
	ctrl.SetRunObjects(&runObjectsStub{})
	result, err := ctrl.GetRun(context.Background(), "a")
	if err != nil || result.Outputs != nil {
		t.Errorf("outputs %s, err %v; want neither", result.Outputs, err)
	}
}
