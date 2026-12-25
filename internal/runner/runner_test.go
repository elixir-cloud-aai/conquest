package runner

import (
	"os"
	"path/filepath"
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

// optionalPluginsAllowed adds an optional plugin that Conquest asks for to
// NXF_PLUGINS_ALLOWED only where the image carries it, in its pinned
// version, under an NXF_PLUGINS_DIR outside NXF_HOME.
func TestOptionalPluginsAllowed(t *testing.T) {
	rt, err := nfengine.ResolveRuntime("25.10.4")
	if err != nil {
		t.Fatal(err)
	}
	base := "nf-ga4gh,nf-amazon"
	bundled := t.TempDir()
	if err := os.MkdirAll(filepath.Join(bundled, "nf-co2footprint-1.2.1"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.MkdirAll(filepath.Join(other, "nf-co2footprint-1.4.1"), 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "plugins", "nf-co2footprint-1.2.1"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		vars map[string]string
		want string
	}{
		{"not asked for", map[string]string{"NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": bundled}, base},
		{"bundled", map[string]string{nfengine.EnvOptionalPlugins: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": bundled}, base + ",nf-co2footprint"},
		{"already allowed", map[string]string{nfengine.EnvOptionalPlugins: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base + ",nf-co2footprint", "NXF_PLUGINS_DIR": bundled}, base + ",nf-co2footprint"},
		{"another version bundled", map[string]string{nfengine.EnvOptionalPlugins: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": other}, base},
		{"no plugins dir", map[string]string{nfengine.EnvOptionalPlugins: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_HOME": home}, base},
		{"plugins dir in NXF_HOME", map[string]string{nfengine.EnvOptionalPlugins: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_HOME": home, "NXF_PLUGINS_DIR": filepath.Join(home, "plugins")}, base},
		{"relative plugins dir", map[string]string{nfengine.EnvOptionalPlugins: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": "plugins"}, base},
		{"unknown plugin", map[string]string{nfengine.EnvOptionalPlugins: "nf-other", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": bundled}, base},
		{"no allow list", map[string]string{nfengine.EnvOptionalPlugins: "nf-co2footprint", "NXF_PLUGINS_DIR": bundled}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := optionalPluginsAllowed(rt, env(c.vars))
			if got != c.want {
				t.Fatalf("NXF_PLUGINS_ALLOWED = %q, want %q", got, c.want)
			}
		})
	}
}

// A runtime without the optional plugin never allows it.
func TestOptionalPluginsAllowedOtherRuntime(t *testing.T) {
	rt, err := nfengine.ResolveRuntime("25.10.2")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "nf-co2footprint-1.2.1"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, notes := optionalPluginsAllowed(rt, env(map[string]string{
		nfengine.EnvOptionalPlugins: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": "nf-ga4gh", "NXF_PLUGINS_DIR": dir,
	}))
	if got != "nf-ga4gh" || len(notes) == 0 {
		t.Fatalf("got %q, notes %v; want nf-ga4gh and a note", got, notes)
	}
}
