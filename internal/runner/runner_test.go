package runner

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
	plugin(t, filepath.Join(bundled, "nf-co2footprint-1.2.1"), "classes/META-INF", "1.2.1")
	other := t.TempDir()
	plugin(t, filepath.Join(other, "nf-co2footprint-1.4.1"), "classes/META-INF", "1.4.1")
	flat := t.TempDir()
	plugin(t, filepath.Join(flat, "nf-co2footprint-1.2.1"), "META-INF", "1.2.1")
	wrong := t.TempDir()
	plugin(t, filepath.Join(wrong, "nf-co2footprint-1.2.1"), "classes/META-INF", "1.0.0")
	empty := t.TempDir()
	if err := os.MkdirAll(filepath.Join(empty, "nf-co2footprint-1.2.1"), 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	plugin(t, filepath.Join(home, "plugins", "nf-co2footprint-1.2.1"), "classes/META-INF", "1.2.1")
	dotdot := filepath.Join(home, "..x", "plugins")
	plugin(t, filepath.Join(dotdot, "nf-co2footprint-1.2.1"), "classes/META-INF", "1.2.1")
	const co2 = nfengine.EnvOptionalPlugins
	cases := []struct {
		name     string
		vars     map[string]string
		want     string
		wantNote string // a note must contain it; "" means no note
	}{
		{"not asked for", map[string]string{"NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": bundled}, base, ""},
		{"bundled", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": bundled}, base + ",nf-co2footprint", ""},
		{"already allowed", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base + ",nf-co2footprint", "NXF_PLUGINS_DIR": bundled}, base + ",nf-co2footprint", ""},
		{"manifest at the top", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": flat}, base + ",nf-co2footprint", ""},
		{"manifest of another version", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": wrong}, base, "no manifest"},
		{"no manifest", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": empty}, base, "no manifest"},
		{"plugins dir in a ..x directory of NXF_HOME", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": dotdot}, base, "inside NXF_HOME"},
		{"another version bundled", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": other}, base, "doesn't carry it"},
		{"no plugins dir", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base}, base, "not an absolute directory"},
		{"plugins dir in NXF_HOME", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": filepath.Join(home, "plugins")}, base, "inside NXF_HOME"},
		{"plugins dir is NXF_HOME", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": home + "/"}, base, "inside NXF_HOME"},
		{"relative plugins dir", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": "plugins"}, base, "not an absolute directory"},
		{"unknown plugin", map[string]string{co2: "nf-other", "NXF_PLUGINS_ALLOWED": base, "NXF_PLUGINS_DIR": bundled}, base, "no optional plugin"},
		{"no allow list", map[string]string{co2: "nf-co2footprint", "NXF_PLUGINS_DIR": bundled}, "", "no NXF_PLUGINS_ALLOWED"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, notes := optionalPluginsAllowed(rt, env(c.vars), home)
			if got != c.want {
				t.Fatalf("NXF_PLUGINS_ALLOWED = %q, want %q", got, c.want)
			}
			joined := strings.Join(notes, "; ")
			if (c.wantNote == "") != (len(notes) == 0) || !strings.Contains(joined, c.wantNote) {
				t.Fatalf("notes %q, want one containing %q", notes, c.wantNote)
			}
		})
	}
}

// plugin writes a plugin directory with a manifest of version v in sub.
func plugin(t *testing.T, dir, sub, v string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "Manifest-Version: 1.0\r\nPlugin-Id: nf-co2footprint\r\nPlugin-Version: " + v + "\r\n"
	if err := os.WriteFile(filepath.Join(dir, sub, "MANIFEST.MF"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Nextflow gets the runner's environment with NXF_HOME, plain logs and the
// allow list replaced, never twice.
func TestNextflowEnv(t *testing.T) {
	environ := []string{"PATH=/bin", "NXF_HOME=/root/.nextflow", "NXF_PLUGINS_ALLOWED=nf-ga4gh", "NXF_ANSI_LOG=true", "NXF_PLUGINS_DIR=/opt/p"}
	got := strings.Join(nextflowEnv(environ, "nf-ga4gh,nf-co2footprint"), " ")
	want := "PATH=/bin NXF_PLUGINS_DIR=/opt/p NXF_HOME=/.nextflow NXF_ANSI_LOG=false NXF_PLUGINS_ALLOWED=nf-ga4gh,nf-co2footprint"
	if got != want {
		t.Errorf("env %q, want %q", got, want)
	}
	if got := strings.Join(nextflowEnv(environ[:1], ""), " "); got != "PATH=/bin NXF_HOME=/.nextflow NXF_ANSI_LOG=false" {
		t.Errorf("without allow list: %q", got)
	}
	// set but empty (Nextflow: no plugin allowed) stays so
	if got := strings.Join(nextflowEnv([]string{"NXF_PLUGINS_ALLOWED="}, ""), " "); got != "NXF_PLUGINS_ALLOWED= NXF_HOME=/.nextflow NXF_ANSI_LOG=false" {
		t.Errorf("empty allow list: %q", got)
	}
}

// A runtime without the optional plugin never allows it.
func TestOptionalPluginsAllowedOtherRuntime(t *testing.T) {
	rt, err := nfengine.ResolveRuntime("25.10.2")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	plugin(t, filepath.Join(dir, "nf-co2footprint-1.2.1"), "classes/META-INF", "1.2.1")
	got, notes := optionalPluginsAllowed(rt, env(map[string]string{
		nfengine.EnvOptionalPlugins: "nf-co2footprint", "NXF_PLUGINS_ALLOWED": "nf-ga4gh", "NXF_PLUGINS_DIR": dir,
	}), nxfHome)
	if got != "nf-ga4gh" || len(notes) == 0 {
		t.Fatalf("got %q, notes %v; want nf-ga4gh and a note", got, notes)
	}
}
