package wes

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anuragxxd/conquest/internal/adapter"
	"github.com/anuragxxd/conquest/internal/controller"
	nfengine "github.com/anuragxxd/conquest/internal/engine/nextflow"
	"github.com/anuragxxd/conquest/internal/storage"
)

// A run naming an nf-co2footprint preset the deployment doesn't have, or
// naming one for another engine, gets 400 from the WES API, naming the
// field.
func TestSubmitRun_CO2FootprintPresetErrors(t *testing.T) {
	reg := adapter.NewRegistry(
		adapter.NewNextflowRunAdapter(adapter.NextflowRunAdapterConfig{
			DefaultRunnerImage: "example.com/conquest-nf-runner:latest",
			CO2Footprint:       true,
			CO2Presets: map[string]nfengine.CO2Preset{
				"site-a": {Location: "FI", PUE: 1.4, MachineType: "compute cluster"},
			},
		}),
		adapter.NewSnakemakeRunAdapter(adapter.SnakemakeRunAdapterConfig{
			DefaultRunnerImage: "example.com/conquest-smk-9.17.3-runner:latest",
			DefaultTaskImage:   "example.com/conquest-snakemake-task:latest",
			DefaultJobs:        1,
			DefaultDiskMB:      1024,
		}),
	)
	ctrl := controller.NewRunController(&wesRunStoreStub{}, &wesTaskStoreStub{}, &wesEventStoreStub{},
		storage.Layout{Bucket: "conquest", Version: "v1"}, reg,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := NewHandler(ctrl)
	for name, body := range map[string]string{
		"unknown preset": `{"workflow_type":"NFL","workflow_type_version":"DSL2","workflow_engine_version":"25.10.4","workflow_url":"https://github.com/acme-org/wf",` +
			`"workflow_engine_parameters":{"revision":"13328f73915ceda9bb794caee2f662230c5a33b6","co2footprint":"site-b"}}`,
		"Snakemake": `{"workflow_type":"SMK","workflow_type_version":"9.17.3","workflow_url":"https://github.com/acme-org/wf",` +
			`"workflow_engine_parameters":{"revision":"13328f73915ceda9bb794caee2f662230c5a33b6","co2footprint":"site-a"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/ga4gh/wes/v1/runs", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.SubmitRun(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "workflow_engine_parameters") || !strings.Contains(rec.Body.String(), "co2footprint") {
				t.Fatalf("status = %d %s, want 400 naming workflow_engine_parameters and co2footprint", rec.Code, rec.Body)
			}
		})
	}
}
