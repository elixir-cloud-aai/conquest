package runner

import (
	"reflect"
	"testing"

	nfengine "github.com/anuragxxd/conquest/internal/engine/nextflow"
)

func env(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func TestResolveRuntimeWithoutPinsUsesTheDefaults(t *testing.T) {
	want, err := nfengine.ResolveRuntime("25.10.4")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, err := resolveRuntime("25.10.4", env(nil))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("runtime = %+v, want %+v", got, want)
	}
}

func TestResolveRuntimeTakesTheImagePins(t *testing.T) {
	got, err := resolveRuntime("25.10.4", env(map[string]string{
		nfengine.EnvPluginPins: "nf-ga4gh@1.6.1-eoc.1",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []nfengine.Plugin{
		{ID: "nf-ga4gh", Version: "1.6.1-eoc.1"},
		{ID: "nf-amazon", Version: "2.9.0"},
	}
	if !reflect.DeepEqual(got.PlatformPlugins, want) {
		t.Fatalf("platform plugins = %+v, want %+v", got.PlatformPlugins, want)
	}
}

func TestResolveRuntimeFailsOnInvalidPins(t *testing.T) {
	if _, err := resolveRuntime("25.10.4", env(map[string]string{
		nfengine.EnvPluginPins: "nf-ga4gh",
	})); err == nil {
		t.Fatal("expected error for a pin without a version")
	}
}

func TestResolveRuntimeFailsOnUnsupportedVersion(t *testing.T) {
	if _, err := resolveRuntime("26.01.0", env(nil)); err == nil {
		t.Fatal("expected error for an unsupported version")
	}
}
