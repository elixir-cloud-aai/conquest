package nextflow

import (
	"fmt"
	"regexp"
	"strings"
)

// Plugin identifies a Nextflow plugin and its pinned version.
type Plugin struct {
	ID      string
	Version string
}

// Identifier returns the plugin identifier used by Nextflow.
func (p Plugin) Identifier() string {
	if p.Version == "" {
		return p.ID
	}
	return p.ID + "@" + p.Version
}

// Runtime describes the platform-supported Nextflow runtime policy for a
// specific engine version.
type Runtime struct {
	Version         string
	PlatformPlugins []Plugin
	AllowedPlugins  []string
	// OptionalPlugins are plugins that a deployment may allow in addition
	// to AllowedPlugins, each in exactly this version: Conquest asks the
	// runner for them (EnvOptionalPlugins), and the runner allows one only
	// where its image carries that version (internal/runner). None is
	// allowed by default.
	OptionalPlugins []Plugin
}

// PluginCO2Footprint is nf-co2footprint, which estimates the energy use and
// emissions of a run's tasks: an optional plugin, allowed with the
// deployment's switch (CONQUEST_NEXTFLOW_CO2FOOTPRINT).
const PluginCO2Footprint = "nf-co2footprint"

// OptionalPluginIDs are the IDs of all optional plugins, of any runtime: a
// runner allows them only as Conquest asks, never from its image's own
// allow list.
var OptionalPluginIDs = []string{PluginCO2Footprint}

// Home is Nextflow's NXF_HOME in runner pods: the runner sets it, and the
// Kubernetes backend mounts an empty volume there, so nothing an image
// installs below it reaches Nextflow.
const Home = "/.nextflow"

// EnvOptionalPlugins is the environment variable that Conquest sets on a
// Nextflow runner pod: the comma-separated IDs of the runtime's optional
// plugins that the deployment allows. The runner adds each to
// NXF_PLUGINS_ALLOWED only where its image carries the pinned version
// outside NXF_HOME.
const EnvOptionalPlugins = "CONQUEST_NEXTFLOW_OPTIONAL_PLUGINS"

// OptionalPlugin returns the optional plugin with the ID id, if rt has one.
func (rt Runtime) OptionalPlugin(id string) (Plugin, bool) {
	for _, p := range rt.OptionalPlugins {
		if p.ID == id {
			return p, true
		}
	}
	return Plugin{}, false
}

var (
	defaultVersion        = "24.10.4"
	supportedOrder        = []string{"24.10.4", "25.04.3", "25.10.2", "25.10.4"}
	platformPluginsLegacy = []Plugin{
		{ID: "nf-ga4gh", Version: "1.3.0"},
		{ID: "nf-amazon", Version: "2.9.0"},
	}
	platformPlugins25_10 = []Plugin{
		{ID: "nf-ga4gh", Version: "1.4.0"},
		{ID: "nf-amazon", Version: "2.9.0"},
	}
	// nf-co2footprint 1.2.1 is the newest release for Nextflow 25.10 (1.3.0
	// and later need 26.04); only 25.10.4 has a runner image that carries
	// it (docker/nf-ga4gh-eoc)
	optionalPlugins25_10_4 = []Plugin{
		{ID: PluginCO2Footprint, Version: "1.2.1"},
	}
	allowedPlugins = []string{
		"nf-ga4gh",
		"nf-amazon",
		"nf-schema",
		"nf-validation",
		"nf-core-utils",
		"nf-fgbio",
		"nf-prov",
	}
	supportedRuntimes = map[string]Runtime{
		"24.10.4": {
			Version:         "24.10.4",
			PlatformPlugins: clonePlugins(platformPluginsLegacy),
			AllowedPlugins:  allowedPlugins,
		},
		"25.04.3": {
			Version:         "25.04.3",
			PlatformPlugins: clonePlugins(platformPluginsLegacy),
			AllowedPlugins:  allowedPlugins,
		},
		"25.10.2": {
			Version:         "25.10.2",
			PlatformPlugins: clonePlugins(platformPlugins25_10),
			AllowedPlugins:  allowedPlugins,
		},
		"25.10.4": {
			Version:         "25.10.4",
			PlatformPlugins: clonePlugins(platformPlugins25_10),
			AllowedPlugins:  allowedPlugins,
			OptionalPlugins: clonePlugins(optionalPlugins25_10_4),
		},
	}
)

func clonePlugins(plugins []Plugin) []Plugin {
	result := make([]Plugin, len(plugins))
	copy(result, plugins)
	return result
}

// DefaultVersion returns the platform default Nextflow version.
func DefaultVersion() string {
	return defaultVersion
}

// SupportedVersions returns the curated list of Nextflow versions the control
// plane understands.
func SupportedVersions() []string {
	versions := make([]string, len(supportedOrder))
	copy(versions, supportedOrder)
	return versions
}

// ResolveRuntime returns the runtime policy for the requested version, or the
// platform default when the request omits workflow_engine_version.
func ResolveRuntime(requested string) (Runtime, error) {
	version := strings.TrimSpace(requested)
	if version == "" {
		version = defaultVersion
	}

	rt, ok := supportedRuntimes[version]
	if !ok {
		return Runtime{}, fmt.Errorf("unsupported nextflow version %q; supported versions: %s", version, strings.Join(supportedOrder, ", "))
	}
	rt.PlatformPlugins = clonePlugins(rt.PlatformPlugins)
	rt.AllowedPlugins = append([]string(nil), rt.AllowedPlugins...)
	rt.OptionalPlugins = clonePlugins(rt.OptionalPlugins)

	return rt, nil
}

// EnvPluginPins is the environment variable of a runner image that pins
// other versions of the platform plugins than the runtime's defaults:
// whitespace-separated "<id>@<version>" entries, each replacing the version
// of a platform plugin of the resolved runtime, e.g.
// "nf-ga4gh@1.6.1-eoc.3". The runner reads it from its own environment, so
// only an image that sets it (and carries those plugin builds, see
// docker/nf-ga4gh-eoc) changes what Nextflow loads; Conquest never sets it.
const EnvPluginPins = "CONQUEST_NEXTFLOW_PLUGIN_PINS"

var (
	pluginIDPattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	pluginVersionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]*$`)
)

// WithPluginPins returns a copy of rt whose platform plugins take the
// versions pinned in pins (see EnvPluginPins). Empty pins return rt
// unchanged. A pin without a version, for a plugin that is no platform
// plugin of rt, or a plugin pinned twice is an error: an image that asks
// for something else than it can get must fail, not run another plugin.
func (rt Runtime) WithPluginPins(pins string) (Runtime, error) {
	out := rt
	out.PlatformPlugins = clonePlugins(rt.PlatformPlugins)
	out.AllowedPlugins = append([]string(nil), rt.AllowedPlugins...)
	out.OptionalPlugins = clonePlugins(rt.OptionalPlugins)

	seen := map[string]bool{}
	for _, entry := range strings.Fields(pins) {
		id, version, ok := strings.Cut(entry, "@")
		if !ok || !pluginIDPattern.MatchString(id) || !pluginVersionPattern.MatchString(version) {
			return Runtime{}, fmt.Errorf("%s: %q is no <id>@<version>", EnvPluginPins, entry)
		}
		if seen[id] {
			return Runtime{}, fmt.Errorf("%s: plugin %q pinned twice", EnvPluginPins, id)
		}
		seen[id] = true

		found := false
		for i := range out.PlatformPlugins {
			if out.PlatformPlugins[i].ID == id {
				out.PlatformPlugins[i].Version = version
				found = true
			}
		}
		if !found {
			return Runtime{}, fmt.Errorf("%s: %q is no platform plugin of Nextflow %s", EnvPluginPins, id, rt.Version)
		}
	}
	return out, nil
}
