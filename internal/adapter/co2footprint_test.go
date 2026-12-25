package adapter

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/anuragxxd/conquest/internal/storage"
)

// nf-co2footprint presets are a Nextflow setting: other engines refuse a
// run that names one (400), instead of running it without a footprint.
func TestPrepareRun_CO2FootprintOnlyForNextflow(t *testing.T) {
	cases := []struct {
		adapter RunAdapter
		req     SubmissionRequest
	}{
		{NewWDLRunAdapter(WDLRunAdapterConfig{
			DefaultRunnerImage: "example.com/conquest-wdl-runner:latest",
		}), SubmissionRequest{
			WorkflowType:             "WDL",
			WorkflowTypeVersion:      "1.1",
			WorkflowURL:              "https://github.com/acme-org/my-wdl-pipelines.git",
			WorkflowEngineParameters: json.RawMessage(`{"revision": "13328f73915ceda9bb794caee2f662230c5a33b6", "main_workflow_path": "main.wdl", "co2footprint": "site-a"}`),
		}},
		{NewSnakemakeRunAdapter(SnakemakeRunAdapterConfig{
			DefaultRunnerImage: "example.com/conquest-smk-9.17.3-runner:latest",
			DefaultTaskImage:   "example.com/conquest-snakemake-task:latest",
			DefaultJobs:        1,
			DefaultDiskMB:      1024,
		}), SubmissionRequest{
			WorkflowType:             "SMK",
			WorkflowTypeVersion:      "9.17.3",
			WorkflowURL:              "https://github.com/snakemake-workflows/dna-seq-gatk-variant-calling",
			WorkflowEngineParameters: json.RawMessage(`{"revision": "13328f73915ceda9bb794caee2f662230c5a33b6", "co2footprint": ""}`),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.adapter.Name(), func(t *testing.T) {
			_, err := tc.adapter.PrepareRun("run-123", tc.req, storage.Layout{Bucket: "conquest", Version: "v1"})
			var verr *ValidationError
			if !errors.As(err, &verr) || verr.Field != "workflow_engine_parameters" || !strings.Contains(verr.Msg, "co2footprint") {
				t.Fatalf("err = %v, want a ValidationError on workflow_engine_parameters naming co2footprint", err)
			}
		})
	}
}
