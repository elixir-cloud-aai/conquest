package nextflow

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestCO2PresetValidate(t *testing.T) {
	ok := CO2Preset{Location: "FI", PUE: 1.4, MachineType: "compute cluster"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid preset: %v", err)
	}
	for name, p := range map[string]CO2Preset{
		"no location":         {PUE: 1.4, MachineType: "local"},
		"lowercase location":  {Location: "fi", PUE: 1.4, MachineType: "local"},
		"long country":        {Location: "FIN", PUE: 1.4, MachineType: "local"},
		"quote in location":   {Location: "FI'", PUE: 1.4, MachineType: "local"},
		"PUE below 1":         {Location: "FI", PUE: 0.9, MachineType: "local"},
		"PUE above 3":         {Location: "FI", PUE: 3.1, MachineType: "local"},
		"PUE NaN":             {Location: "FI", PUE: math.NaN(), MachineType: "local"},
		"PUE Inf":             {Location: "FI", PUE: math.Inf(1), MachineType: "local"},
		"no PUE":              {Location: "FI", MachineType: "local"},
		"unknown machine":     {Location: "FI", PUE: 1.4, MachineType: "cluster"},
		"no machine":          {Location: "FI", PUE: 1.4},
		"compute_cluster pin": {Location: "FI", PUE: 1.4, MachineType: "compute_cluster"},
	} {
		if err := p.Validate(); err == nil {
			t.Errorf("%s: %+v accepted", name, p)
		}
	}
	for _, loc := range []string{"DE", "US-CAL-CISO", "GB-NIR", "IN-NO"} {
		if err := (CO2Preset{Location: loc, PUE: 1, MachineType: "cloud"}).Validate(); err != nil {
			t.Errorf("location %s: %v", loc, err)
		}
	}
	if err := (CO2Preset{Location: "FI", PUE: 3, MachineType: "local"}).Validate(); err != nil {
		t.Errorf("PUE 3.0: %v", err)
	}
}

func TestValidCO2PresetName(t *testing.T) {
	for _, n := range []string{"tesk-fi", "a", "site1", strings.Repeat("a", 63)} {
		if !validCO2PresetName(n) {
			t.Errorf("%q refused", n)
		}
	}
	for _, n := range []string{"", "-fi", "TESK", "tesk_fi", "tesk fi", strings.Repeat("a", 64)} {
		if validCO2PresetName(n) {
			t.Errorf("%q accepted", n)
		}
	}
}

// The plugin's own list (nf-co2footprint 1.2.1, CO2FootprintConfig
// supportedMachineTypes): a preset may use exactly these.
var pluginMachineTypes = []string{"local", "compute cluster", "cloud"}

func TestCO2MachineTypesMatchPlugin(t *testing.T) {
	if !slices.Equal(CO2MachineTypes, pluginMachineTypes) {
		t.Fatalf("CO2MachineTypes %q, plugin %q", CO2MachineTypes, pluginMachineTypes)
	}
}

func TestCO2FootprintConfig(t *testing.T) {
	got := CO2FootprintConfig(CO2Preset{Location: "US-CAL-CISO", PUE: 1.25, MachineType: "compute cluster"})
	want := `co2footprint {
  location = 'US-CAL-CISO'
  pue = 1.25
  machineType = 'compute cluster'
  trace {
    enabled = true
    file = '/workspace/co2footprint/co2footprint_trace.txt'
  }
  summary {
    enabled = true
    file = '/workspace/co2footprint/co2footprint_summary.txt'
  }
  report {
    enabled = true
    file = '/workspace/co2footprint/co2footprint_report.html'
  }
  dataFile {
    enabled = true
    file = '/workspace/co2footprint/co2footprint_data.yaml'
  }
}
`
	if got != want {
		t.Errorf("config:\n%s\nwant:\n%s", got, want)
	}
	for _, m := range pluginMachineTypes {
		if !strings.Contains(CO2FootprintConfig(CO2Preset{Location: "FI", PUE: 1, MachineType: m}), "machineType = '"+m+"'") {
			t.Errorf("machine type %q not rendered", m)
		}
	}
}

func TestParseCO2Presets(t *testing.T) {
	presets, err := ParseCO2Presets(`{"tesk-fi":{"location":"FI","pue":1.4,"machineType":"compute cluster"}}`)
	if err != nil || presets["tesk-fi"] != (CO2Preset{Location: "FI", PUE: 1.4, MachineType: "compute cluster"}) {
		t.Fatalf("presets %v, err %v", presets, err)
	}
	if p, err := ParseCO2Presets(" "); err != nil || len(p) != 0 {
		t.Errorf("empty: %v, %v", p, err)
	}
	for name, raw := range map[string]string{
		"not JSON":      `{`,
		"bad name":      `{"Tesk":{"location":"FI","pue":1.4,"machineType":"local"}}`,
		"bad preset":    `{"tesk-fi":{"location":"FI","pue":5,"machineType":"local"}}`,
		"unknown field": `{"tesk-fi":{"location":"FI","pue":1.4,"machineType":"local","ci":0}}`,
		"emApiKey":      `{"tesk-fi":{"location":"FI","pue":1.4,"machineType":"local","emApiKey":"x"}}`,
		"null":          `null`,
		"array":         `[]`,
		"trailing data": `{"tesk-fi":{"location":"FI","pue":1.4,"machineType":"local"}} {}`,
	} {
		if _, err := ParseCO2Presets(raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, raw := range []string{`null`, `{"location":"FI","pue":1.4,"machineType":"local"} x`} {
		if _, err := ParseCO2Preset(raw); err == nil {
			t.Errorf("ParseCO2Preset(%s): accepted", raw)
		}
	}
	b, _ := json.Marshal(CO2Preset{Location: "FI", PUE: 1.4, MachineType: "local"})
	if string(b) != `{"location":"FI","pue":1.4,"machineType":"local"}` {
		t.Errorf("JSON %s", b)
	}
}

// docker/nf-ga4gh-eoc/co2footprint.config is what the eoc image's CI check
// runs Nextflow with: the block that Conquest renders for this preset.
func TestCO2FootprintConfigFixture(t *testing.T) {
	b, err := os.ReadFile("../../../docker/nf-ga4gh-eoc/co2footprint.config")
	if err != nil {
		t.Fatal(err)
	}
	want := CO2FootprintConfig(CO2Preset{Location: "FI", PUE: 1.4, MachineType: "compute cluster"})
	if string(b) != want {
		t.Errorf("fixture:\n%s\nwant (go test output; rewrite the fixture):\n%s", b, want)
	}
}
