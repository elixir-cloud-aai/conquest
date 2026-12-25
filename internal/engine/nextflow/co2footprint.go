package nextflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// CO2Preset is an operator's setting of nf-co2footprint for one site: the
// only values a run may get, by name (workflow_engine_parameters
// co2footprint). Everything else of the plugin's configuration stays as
// the plugin or the workflow sets it.
type CO2Preset struct {
	// Location is an Electricity Maps zone (for example FI, US-CAL-CISO).
	Location string `json:"location"`
	// PUE is the power usage effectiveness of the site, from 1.0 to 3.0.
	PUE float64 `json:"pue"`
	// MachineType is one of CO2MachineTypes.
	MachineType string `json:"machineType"`
}

// CO2MachineTypes are the plugin's machine types (nf-co2footprint 1.2.1,
// supportedMachineTypes).
var CO2MachineTypes = []string{"local", "compute cluster", "cloud"}

// EnvCO2Preset carries the run's preset (JSON) to the runner.
const EnvCO2Preset = "CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESET"

// CO2FootprintDir is where the runner has the plugin write its files:
// local paths, as the plugin writes them with Path.of (an s3:// URI would
// be a local path too).
const CO2FootprintDir = "/workspace/co2footprint"

// CO2FootprintFiles are the files the plugin writes in CO2FootprintDir,
// by the plugin's config scope.
var CO2FootprintFiles = []struct{ Scope, Name string }{
	{"trace", "co2footprint_trace.txt"},
	{"summary", "co2footprint_summary.txt"},
	{"report", "co2footprint_report.html"},
	{"dataFile", "co2footprint_data.yaml"},
}

var (
	co2PresetName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	co2Location   = regexp.MustCompile(`^[A-Z]{2}(-[A-Z0-9]+)*$`)
)

// validCO2PresetName reports whether name may name a preset.
func validCO2PresetName(name string) bool { return co2PresetName.MatchString(name) }

// Validate checks a preset; only a valid one reaches a Nextflow config.
func (p CO2Preset) Validate() error {
	if !co2Location.MatchString(p.Location) {
		return fmt.Errorf("location %q is not a zone code (for example FI or US-CAL-CISO)", p.Location)
	}
	if !(p.PUE >= 1 && p.PUE <= 3) { // also NaN
		return fmt.Errorf("pue %v is not from 1.0 to 3.0", p.PUE)
	}
	if !slices.Contains(CO2MachineTypes, p.MachineType) {
		return fmt.Errorf("machineType %q is not one of %q", p.MachineType, CO2MachineTypes)
	}
	return nil
}

// ParseCO2Presets parses and checks the operator's presets, a JSON object
// of name to preset; unknown fields are refused. Empty: no presets.
func ParseCO2Presets(raw string) (map[string]CO2Preset, error) {
	presets := map[string]CO2Preset{}
	if strings.TrimSpace(raw) == "" {
		return presets, nil
	}
	if err := decodeObject(raw, &presets); err != nil {
		return nil, err
	}
	for name, p := range presets {
		if !validCO2PresetName(name) {
			return nil, fmt.Errorf("preset name %q: lowercase letters, digits and dashes, at most 63", name)
		}
		if err := p.Validate(); err != nil {
			return nil, fmt.Errorf("preset %s: %w", name, err)
		}
	}
	return presets, nil
}

// ParseCO2Preset parses and checks one preset (EnvCO2Preset).
func ParseCO2Preset(raw string) (CO2Preset, error) {
	var p CO2Preset
	if err := decodeObject(raw, &p); err != nil {
		return CO2Preset{}, err
	}
	return p, p.Validate()
}

// decodeObject decodes raw, a single JSON object (not null) without
// unknown fields, into v.
func decodeObject(raw string, v any) error {
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		return errors.New("not a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("data after the JSON object")
	}
	return nil
}

// CO2FootprintConfig renders the plugin's configuration for a valid preset:
// its three values and the files in CO2FootprintDir, all on (the data
// file is off by default).
func CO2FootprintConfig(p CO2Preset) string {
	var b strings.Builder
	b.WriteString("co2footprint {\n")
	fmt.Fprintf(&b, "  location = '%s'\n", p.Location)
	fmt.Fprintf(&b, "  pue = %s\n", strconv.FormatFloat(p.PUE, 'f', -1, 64))
	fmt.Fprintf(&b, "  machineType = '%s'\n", p.MachineType)
	for _, f := range CO2FootprintFiles {
		fmt.Fprintf(&b, "  %s {\n    enabled = true\n    file = '%s/%s'\n  }\n", f.Scope, CO2FootprintDir, f.Name)
	}
	b.WriteString("}\n")
	return b.String()
}
