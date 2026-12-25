package nextflow

import (
	"reflect"
	"slices"
	"testing"
)

func TestResolveRuntime_DefaultsToPlatformVersion(t *testing.T) {
	rt, err := ResolveRuntime("")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if rt.Version != DefaultVersion() {
		t.Fatalf("version = %q, want %q", rt.Version, DefaultVersion())
	}
}

func TestResolveRuntime_SupportsKnownVersions(t *testing.T) {
	for _, version := range SupportedVersions() {
		rt, err := ResolveRuntime(version)
		if err != nil {
			t.Fatalf("ResolveRuntime(%q) unexpected error: %v", version, err)
		}
		if rt.Version != version {
			t.Fatalf("ResolveRuntime(%q) version = %q", version, rt.Version)
		}
		if len(rt.PlatformPlugins) == 0 {
			t.Fatalf("ResolveRuntime(%q) missing platform plugins", version)
		}
		if len(rt.AllowedPlugins) == 0 {
			t.Fatalf("ResolveRuntime(%q) missing allowed plugins", version)
		}
	}
}

func TestResolveRuntime_RejectsUnsupportedVersion(t *testing.T) {
	if _, err := ResolveRuntime("26.01.0"); err == nil {
		t.Fatal("expected error for unsupported version")
	}
}

func TestResolveRuntime_UsesVersionSpecificPlatformPlugins(t *testing.T) {
	legacy, err := ResolveRuntime("24.10.4")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	modern, err := ResolveRuntime("25.10.4")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got := legacy.PlatformPlugins[0].Identifier(); got != "nf-ga4gh@1.3.0" {
		t.Fatalf("legacy nf-ga4gh plugin = %q, want nf-ga4gh@1.3.0", got)
	}
	if got := modern.PlatformPlugins[0].Identifier(); got != "nf-ga4gh@1.4.0" {
		t.Fatalf("25.10 nf-ga4gh plugin = %q, want nf-ga4gh@1.4.0", got)
	}
}

func TestSupportedVersions_ReturnsCopy(t *testing.T) {
	got := SupportedVersions()
	got[0] = "mutated"

	if reflect.DeepEqual(got, SupportedVersions()) {
		t.Fatal("SupportedVersions should return a defensive copy")
	}
}

func TestResolveRuntime_ReturnsDefensiveCopies(t *testing.T) {
	rt, err := ResolveRuntime("24.10.4")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	rt.PlatformPlugins[0].Version = "mutated"
	rt.AllowedPlugins[0] = "mutated"

	rt2, err := ResolveRuntime("24.10.4")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rt2.PlatformPlugins[0].Version != "1.3.0" {
		t.Fatalf("platform plugin version = %q", rt2.PlatformPlugins[0].Version)
	}
	if rt2.AllowedPlugins[0] != "nf-ga4gh" {
		t.Fatalf("allowed plugin[0] = %q", rt2.AllowedPlugins[0])
	}
}

// Older nf-core-style workflows declare nf-validation (the predecessor of
// nf-schema) in their nextflow.config; Nextflow refuses the whole run when
// a declared plugin is not allowed.
func TestResolveRuntime_AllowsNfValidation(t *testing.T) {
	for _, version := range SupportedVersions() {
		rt, err := ResolveRuntime(version)
		if err != nil {
			t.Fatalf("ResolveRuntime(%q) unexpected error: %v", version, err)
		}
		if !slices.Contains(rt.AllowedPlugins, "nf-validation") {
			t.Fatalf("ResolveRuntime(%q) allowed plugins %q lack nf-validation", version, rt.AllowedPlugins)
		}
	}
}

func TestWithPluginPins_EmptyKeepsRuntime(t *testing.T) {
	rt, err := ResolveRuntime("25.10.4")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, pins := range []string{"", "  \t\n"} {
		got, err := rt.WithPluginPins(pins)
		if err != nil {
			t.Fatalf("WithPluginPins(%q) unexpected error: %v", pins, err)
		}
		if !reflect.DeepEqual(got, rt) {
			t.Fatalf("WithPluginPins(%q) = %+v, want %+v", pins, got, rt)
		}
	}
}

func TestWithPluginPins_ReplacesPlatformPluginVersion(t *testing.T) {
	rt, err := ResolveRuntime("25.10.4")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, err := rt.WithPluginPins(" nf-ga4gh@1.6.1-eoc.1 ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []Plugin{
		{ID: "nf-ga4gh", Version: "1.6.1-eoc.1"},
		{ID: "nf-amazon", Version: "2.9.0"},
	}
	if !reflect.DeepEqual(got.PlatformPlugins, want) {
		t.Fatalf("platform plugins = %+v, want %+v", got.PlatformPlugins, want)
	}
	if got.Version != rt.Version || !reflect.DeepEqual(got.AllowedPlugins, rt.AllowedPlugins) {
		t.Fatalf("WithPluginPins changed more than the plugin pins: %+v", got)
	}
	// rt itself stays as it was
	if rt.PlatformPlugins[0].Version != "1.4.0" {
		t.Fatalf("WithPluginPins changed its receiver: %+v", rt.PlatformPlugins)
	}
}

func TestWithPluginPins_ReplacesSeveral(t *testing.T) {
	rt, err := ResolveRuntime("25.10.4")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, err := rt.WithPluginPins("nf-amazon@2.9.1\nnf-ga4gh@1.6.1-eoc.2")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []Plugin{
		{ID: "nf-ga4gh", Version: "1.6.1-eoc.2"},
		{ID: "nf-amazon", Version: "2.9.1"},
	}
	if !reflect.DeepEqual(got.PlatformPlugins, want) {
		t.Fatalf("platform plugins = %+v, want %+v", got.PlatformPlugins, want)
	}
}

func TestWithPluginPins_RejectsInvalidPins(t *testing.T) {
	rt, err := ResolveRuntime("25.10.4")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, pins := range []string{
		"nf-ga4gh",                       // no version
		"nf-ga4gh@",                      // empty version
		"@1.6.1",                         // no ID
		"nf-ga4gh@1.6.1@2",               // two versions
		"nf-prov@1.2.0",                  // allowed, but no platform plugin
		"nf-unknown@1.0.0",               // no platform plugin
		"nf-ga4gh@1.6.1 nf-ga4gh@1.6.2",  // the same plugin twice
		"nf-ga4gh@1.6.1'\n}",             // would break out of the config's quotes
		"nf-ga4gh@1.6.1,nf-amazon@2.9.0", // commas don't separate
		"NF-GA4GH@1.6.1",                 // plugin IDs are lower case
	} {
		if _, err := rt.WithPluginPins(pins); err == nil {
			t.Errorf("WithPluginPins(%q): expected error", pins)
		}
	}
}

// Optional plugins are pinned per runtime and never allowed by default:
// nf-co2footprint 1.2.1 (built for Nextflow 25.10) only for 25.10.4.
func TestResolveRuntime_OptionalPlugins(t *testing.T) {
	for _, version := range SupportedVersions() {
		rt, err := ResolveRuntime(version)
		if err != nil {
			t.Fatalf("ResolveRuntime(%q): %v", version, err)
		}
		p, ok := rt.OptionalPlugin(PluginCO2Footprint)
		if version == "25.10.4" {
			if !ok || p.Identifier() != "nf-co2footprint@1.2.1" {
				t.Fatalf("25.10.4 optional nf-co2footprint = %+v, %v; want nf-co2footprint@1.2.1", p, ok)
			}
		} else if ok {
			t.Fatalf("Nextflow %s has optional nf-co2footprint %+v, want none", version, p)
		}
		if slices.Contains(rt.AllowedPlugins, PluginCO2Footprint) {
			t.Fatalf("Nextflow %s allows nf-co2footprint by default", version)
		}
	}
}

// The optional plugins of a resolved runtime are a copy: changing them
// doesn't change the policy.
func TestResolveRuntime_OptionalPluginsAreCopied(t *testing.T) {
	rt, err := ResolveRuntime("25.10.4")
	if err != nil {
		t.Fatal(err)
	}
	rt.OptionalPlugins[0].Version = "9.9.9"
	again, _ := ResolveRuntime("25.10.4")
	if p, _ := again.OptionalPlugin(PluginCO2Footprint); p.Version != "1.2.1" {
		t.Fatalf("policy changed through a copy: %+v", p)
	}
}
