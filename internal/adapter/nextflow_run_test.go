package adapter

import (
	"encoding/json"
	"errors"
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
// The plugin is asked for only for a run that picks a preset, which goes
// to the runner; the runner, not the server, allows the plugin.
func TestNextflowRunAdapter_PrepareRun_CO2Preset(t *testing.T) {
	presets := map[string]nfengine.CO2Preset{"tesk-fi": {Location: "FI", PUE: 1.4, MachineType: "compute cluster"}}
	newAdapter := func(on bool, presets map[string]nfengine.CO2Preset) *NextflowRunAdapter {
		return NewNextflowRunAdapter(NextflowRunAdapterConfig{
			DefaultRunnerImage:    "example.com/conquest-nf-24.10.4-runner:latest",
			RunnerImagesByVersion: map[string]string{"25.10.2": "example.com/r:25.10.2", "25.10.4": "example.com/r:25.10.4"},
			InternalBaseURL:       "http://conquest.services.svc.cluster.local",
			S3Endpoint:            "http://minio:9000",
			S3Region:              "us-east-1",
			CO2Footprint:          on,
			CO2Presets:            presets,
		})
	}
	prepare := func(a *NextflowRunAdapter, version, params string) (*PreparedRun, error) {
		return a.PrepareRun("run-123", SubmissionRequest{
			WorkflowType:             "NFL",
			WorkflowTypeVersion:      "DSL2",
			WorkflowURL:              "https://github.com/nf-core/rnaseq",
			WorkflowEngineVersion:    version,
			WorkflowEngineParameters: json.RawMessage(params),
		}, storage.Layout{Bucket: "conquest", Version: "v1"})
	}
	envOf := func(p *PreparedRun) map[string]string {
		env := map[string]string{}
		for _, e := range p.RunnerSpec.Env {
			env[e.Name] = e.Value
		}
		return env
	}
	const rev = `"revision":"13328f73915ceda9bb794caee2f662230c5a33b6"`

	prepared, err := prepare(newAdapter(true, presets), "25.10.4", `{`+rev+`,"co2footprint":"tesk-fi"}`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	env := envOf(prepared)
	if env[nfengine.EnvOptionalPlugins] != nfengine.PluginCO2Footprint ||
		env[nfengine.EnvCO2Preset] != `{"location":"FI","pue":1.4,"machineType":"compute cluster"}` {
		t.Fatalf("env %v", env)
	}
	if strings.Contains(env["NXF_PLUGINS_ALLOWED"], nfengine.PluginCO2Footprint) {
		t.Fatalf("NXF_PLUGINS_ALLOWED = %q: only the runner may add the plugin", env["NXF_PLUGINS_ALLOWED"])
	}
	var stored struct {
		Params map[string]any `json:"workflow_engine_parameters"`
	}
	if err := json.Unmarshal(prepared.RequestPayload, &stored); err != nil || stored.Params["co2footprint"] != "tesk-fi" {
		t.Fatalf("stored request %s: want the preset's name", prepared.RequestPayload)
	}

	// without a preset: no plugin, whatever the switch
	for _, on := range []bool{true, false} {
		prepared, err := prepare(newAdapter(on, presets), "25.10.4", `{`+rev+`}`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if env := envOf(prepared); env[nfengine.EnvOptionalPlugins] != "" || env[nfengine.EnvCO2Preset] != "" {
			t.Fatalf("switch %v, no preset: env %v", on, env)
		}
	}

	for name, c := range map[string]struct {
		a       *NextflowRunAdapter
		version string
		preset  string
	}{
		"unknown preset":        {newAdapter(true, presets), "25.10.4", `"tesk-cz"`},
		"switch off":            {newAdapter(false, presets), "25.10.4", `"tesk-fi"`},
		"no presets":            {newAdapter(true, nil), "25.10.4", `"tesk-fi"`},
		"runtime without it":    {newAdapter(true, presets), "25.10.2", `"tesk-fi"`},
		"not a name":            {newAdapter(true, presets), "25.10.4", `{"location":"FI"}`},
		"inline config refused": {newAdapter(true, presets), "25.10.4", `"tesk-fi\nprocess.executor='local'"`},
	} {
		_, err := prepare(c.a, c.version, `{`+rev+`,"co2footprint":`+c.preset+`}`)
		var ve *ValidationError
		if !errors.As(err, &ve) || ve.Field != "workflow_engine_parameters" {
			t.Errorf("%s: err %v, want a validation error of workflow_engine_parameters", name, err)
		}
	}
}
