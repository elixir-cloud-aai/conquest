package adapter

import (
	"encoding/json"
	"strings"
	"testing"

	nfengine "github.com/anuragxxd/conquest/internal/engine/nextflow"
	"github.com/anuragxxd/conquest/internal/storage"
)

func TestNextflowRunAdapter_PrepareRun_DefaultVersionAndImage(t *testing.T) {
	adapter := NewNextflowRunAdapter(NextflowRunAdapterConfig{
		DefaultRunnerImage: "example.com/conquest-nf-24.10.4-runner:latest",
		InternalBaseURL:    "http://conquest.services.svc.cluster.local",
		S3Endpoint:         "http://minio.platform.svc.cluster.local:9000",
		S3Region:           "us-east-1",
	})

	prepared, err := adapter.PrepareRun("run-123", SubmissionRequest{
		WorkflowType:        "NFL",
		WorkflowTypeVersion: "DSL2",
		WorkflowURL:         "https://github.com/nf-core/rnaseq.git",
		WorkflowEngineParameters: json.RawMessage(`{
			"revision": "13328f73915ceda9bb794caee2f662230c5a33b6",
			"profiles": [" docker ", "test"]
		}`),
		WorkflowParams: json.RawMessage(`{"input":"samplesheet.csv"}`),
	}, storage.Layout{Bucket: "conquest", Version: "v1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if prepared.WorkflowEngineVersion != "24.10.4" {
		t.Fatalf("engine version = %q", prepared.WorkflowEngineVersion)
	}
	if prepared.RunnerSpec.Image != "example.com/conquest-nf-24.10.4-runner:latest" {
		t.Fatalf("runner image = %q", prepared.RunnerSpec.Image)
	}

	var normalized struct {
		WorkflowURL              string          `json:"workflow_url"`
		WorkflowEngine           string          `json:"workflow_engine"`
		WorkflowEngineVersion    string          `json:"workflow_engine_version"`
		WorkflowEngineParameters json.RawMessage `json:"workflow_engine_parameters"`
	}
	if err := json.Unmarshal(prepared.RequestPayload, &normalized); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if normalized.WorkflowURL != "https://github.com/nf-core/rnaseq" {
		t.Fatalf("workflow_url = %q", normalized.WorkflowURL)
	}
	if normalized.WorkflowEngine != "nextflow" {
		t.Fatalf("workflow_engine = %q", normalized.WorkflowEngine)
	}
	if normalized.WorkflowEngineVersion != "24.10.4" {
		t.Fatalf("workflow_engine_version = %q", normalized.WorkflowEngineVersion)
	}

	args := prepared.RunnerSpec.Args
	foundProfiles := false
	foundRunLogKey := false
	for i, arg := range args {
		if arg == "--profiles" && i+1 < len(args) && args[i+1] == "docker,test" {
			foundProfiles = true
		}
		if arg == "--run-log-key" && i+1 < len(args) && args[i+1] == "v1/workflow-runs/run-123/logs/run.log" {
			foundRunLogKey = true
		}
	}
	if !foundProfiles {
		t.Fatal("runner args missing normalized profiles")
	}
	if !foundRunLogKey {
		t.Fatal("runner args missing run log key")
	}
}

func TestNextflowRunAdapter_PrepareRun_UsesVersionSpecificImage(t *testing.T) {
	adapter := NewNextflowRunAdapter(NextflowRunAdapterConfig{
		DefaultRunnerImage: "example.com/conquest-nf-24.10.4-runner:latest",
		RunnerImagesByVersion: map[string]string{
			"25.04.3": "example.com/conquest-nf-25.04.3-runner:latest",
		},
		InternalBaseURL: "http://conquest.services.svc.cluster.local",
		S3Endpoint:      "http://minio.platform.svc.cluster.local:9000",
		S3Region:        "us-east-1",
	})

	prepared, err := adapter.PrepareRun("run-123", SubmissionRequest{
		WorkflowType:             "NFL",
		WorkflowTypeVersion:      "DSL2",
		WorkflowURL:              "https://github.com/nf-core/rnaseq",
		WorkflowEngineVersion:    "25.04.3",
		WorkflowEngineParameters: json.RawMessage(`{"revision":"13328f73915ceda9bb794caee2f662230c5a33b6"}`),
	}, storage.Layout{Bucket: "conquest", Version: "v1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if prepared.RunnerSpec.Image != "example.com/conquest-nf-25.04.3-runner:latest" {
		t.Fatalf("runner image = %q", prepared.RunnerSpec.Image)
	}
}

func TestNextflowRunAdapter_PrepareRun_RejectsMissingConfiguredImage(t *testing.T) {
	adapter := NewNextflowRunAdapter(NextflowRunAdapterConfig{
		DefaultRunnerImage: "example.com/conquest-nf-24.10.4-runner:latest",
		InternalBaseURL:    "http://conquest.services.svc.cluster.local",
		S3Endpoint:         "http://minio.platform.svc.cluster.local:9000",
		S3Region:           "us-east-1",
	})

	_, err := adapter.PrepareRun("run-123", SubmissionRequest{
		WorkflowType:             "NFL",
		WorkflowTypeVersion:      "DSL2",
		WorkflowURL:              "https://github.com/nf-core/rnaseq",
		WorkflowEngineVersion:    "25.04.3",
		WorkflowEngineParameters: json.RawMessage(`{"revision":"13328f73915ceda9bb794caee2f662230c5a33b6"}`),
	}, storage.Layout{Bucket: "conquest", Version: "v1"})
	if err == nil {
		t.Fatal("expected missing image error")
	}
	ve, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("expected validation error, got %T", err)
	}
	if ve.Field != "workflow_engine_version" {
		t.Fatalf("field = %q", ve.Field)
	}
}

func TestNextflowRunAdapter_PrepareRun_RejectsInvalidWorkflowParams(t *testing.T) {
	adapter := NewNextflowRunAdapter(NextflowRunAdapterConfig{
		DefaultRunnerImage: "example.com/conquest-nf-24.10.4-runner:latest",
		InternalBaseURL:    "http://conquest.services.svc.cluster.local",
		S3Endpoint:         "http://minio.platform.svc.cluster.local:9000",
		S3Region:           "us-east-1",
	})

	_, err := adapter.PrepareRun("run-123", SubmissionRequest{
		WorkflowType:             "NFL",
		WorkflowTypeVersion:      "DSL2",
		WorkflowURL:              "https://github.com/nf-core/rnaseq",
		WorkflowEngineParameters: json.RawMessage(`{"revision":"13328f73915ceda9bb794caee2f662230c5a33b6"}`),
		WorkflowParams:           json.RawMessage(`[]`),
	}, storage.Layout{Bucket: "conquest", Version: "v1"})
	if err == nil {
		t.Fatal("expected workflow params validation error")
	}
}

func TestNextflowRunAdapter_PrepareRun_MainScript(t *testing.T) {
	adapter := NewNextflowRunAdapter(NextflowRunAdapterConfig{
		DefaultRunnerImage: "example.com/conquest-nf-24.10.4-runner:latest",
		InternalBaseURL:    "http://conquest.services.svc.cluster.local",
		S3Endpoint:         "http://minio.platform.svc.cluster.local:9000",
		S3Region:           "us-east-1",
	})
	submit := func(mainScript string) (*PreparedRun, error) {
		return adapter.PrepareRun("run-123", SubmissionRequest{
			WorkflowType:             "NFL",
			WorkflowTypeVersion:      "DSL2",
			WorkflowURL:              "https://github.com/org/repo",
			WorkflowEngineParameters: json.RawMessage(`{"revision":"13328f73915ceda9bb794caee2f662230c5a33b6","main_script":` + mustJSON(t, mainScript) + `}`),
		}, storage.Layout{Bucket: "conquest", Version: "v1"})
	}

	prepared, err := submit("./steers_fastqc/main.nf")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	args := prepared.RunnerSpec.Args
	found := false
	for i, arg := range args {
		if arg == "--main-script" && i+1 < len(args) && args[i+1] == "steers_fastqc/main.nf" {
			found = true
		}
	}
	if !found {
		t.Fatalf("runner args missing --main-script: %q", args)
	}

	for _, bad := range []string{"../main.nf", "/main.nf", "main.groovy"} {
		_, err := submit(bad)
		ve, ok := err.(*ValidationError)
		if !ok {
			t.Fatalf("main_script %q: expected validation error, got %v", bad, err)
		}
		if ve.Field != "workflow_engine_parameters" {
			t.Fatalf("main_script %q: field = %q", bad, ve.Field)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// With CO2Footprint on, a run of a runtime with nf-co2footprint as an
// optional plugin asks its runner for it (nfengine.EnvOptionalPlugins);
// the runner allows it only where the image carries it.
func TestNextflowRunAdapter_PrepareRun_OptionalCO2Footprint(t *testing.T) {
	for _, c := range []struct {
		name    string
		on      bool
		version string
		want    bool
	}{
		{"on, 25.10.4", true, "25.10.4", true},
		{"off, 25.10.4", false, "25.10.4", false},
		{"on, 25.10.2", true, "25.10.2", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := NewNextflowRunAdapter(NextflowRunAdapterConfig{
				DefaultRunnerImage:    "example.com/conquest-nf-24.10.4-runner:latest",
				RunnerImagesByVersion: map[string]string{"25.10.2": "example.com/r:25.10.2", "25.10.4": "example.com/r:25.10.4"},
				InternalBaseURL:       "http://conquest.services.svc.cluster.local",
				S3Endpoint:            "http://minio:9000",
				S3Region:              "us-east-1",
				CO2Footprint:          c.on,
			})
			prepared, err := a.PrepareRun("run-123", SubmissionRequest{
				WorkflowType:             "NFL",
				WorkflowTypeVersion:      "DSL2",
				WorkflowURL:              "https://github.com/nf-core/rnaseq",
				WorkflowEngineVersion:    c.version,
				WorkflowEngineParameters: json.RawMessage(`{"revision":"13328f73915ceda9bb794caee2f662230c5a33b6"}`),
			}, storage.Layout{Bucket: "conquest", Version: "v1"})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			got := ""
			for _, e := range prepared.RunnerSpec.Env {
				if e.Name == nfengine.EnvOptionalPlugins {
					got = e.Value
				}
				if e.Name == "NXF_PLUGINS_ALLOWED" && strings.Contains(e.Value, nfengine.PluginCO2Footprint) {
					t.Fatalf("NXF_PLUGINS_ALLOWED = %q: only the runner may add the plugin", e.Value)
				}
			}
			if (got == nfengine.PluginCO2Footprint) != c.want || (!c.want && got != "") {
				t.Fatalf("%s = %q, want set: %v", nfengine.EnvOptionalPlugins, got, c.want)
			}
		})
	}
}
