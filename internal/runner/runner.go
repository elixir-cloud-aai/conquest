// Package runner implements the Nextflow runner logic that executes inside
// the runner K8s Job. It generates config, runs Nextflow, captures logs,
// and uploads the run log to S3.
package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/anuragxxd/conquest/internal/adapter"
	nfengine "github.com/anuragxxd/conquest/internal/engine/nextflow"
	"github.com/anuragxxd/conquest/internal/runnerauth"

	"github.com/anuragxxd/conquest/internal/sharedfs"
)

// Config holds the runner invocation parameters, parsed from CLI flags.
type Config struct {
	RunID           string
	NextflowVersion string
	RepoURL         string
	Revision        string
	Entry           string
	MainScript      string
	Profiles        []string
	WorkDirPrefix   string // s3://bucket/v1/workflow-runs/<id>/work/nextflow/
	OutputDirPrefix string // s3://bucket/v1/workflow-runs/<id>/outputs/
	RunLogKey       string
	InternalTESBase string // http://conquest.svc/internal/runs/<id>
	S3Endpoint      string
	S3Bucket        string
	S3Region        string
}

// Run executes the Nextflow runner workflow.
func Run(ctx context.Context, cfg Config, log *slog.Logger) error {
	// Shared workspaces are written by both this runner and task pods that may
	// run as a different UID. Clear the umask so everything we create stays
	// group/other writable. No-op for emptydir runs.
	sharedfs.ApplyUmask(log)

	log.Info("starting nextflow runner",
		"run_id", cfg.RunID,
		"nextflow_version", cfg.NextflowVersion,
		"repo_url", cfg.RepoURL,
		"revision", cfg.Revision,
	)

	// Read workflow params from env if set.
	var workflowParams json.RawMessage
	if v := os.Getenv("CONQUEST_WORKFLOW_PARAMS"); v != "" {
		workflowParams = json.RawMessage(v)
	}

	runtime, err := resolveRuntime(cfg.NextflowVersion, os.Getenv)
	if err != nil {
		return fmt.Errorf("resolve nextflow runtime: %w", err)
	}
	log.Info("nextflow platform plugins", "plugins", pluginIdentifiers(runtime.PlatformPlugins))
	pluginsAllowed, notes := optionalPluginsAllowed(runtime, os.Getenv, nxfHome)
	for _, note := range notes {
		log.Warn("nextflow optional plugin not allowed", "reason", note)
	}
	co2Preset, err := runCO2Preset(os.Getenv, pluginsAllowed, notes)
	if err != nil {
		return err
	}

	// Generate Nextflow config.
	nfCfg := adapter.NextflowRunConfig{
		RunID:           cfg.RunID,
		Runtime:         runtime,
		RepoURL:         cfg.RepoURL,
		Revision:        cfg.Revision,
		Entry:           cfg.Entry,
		MainScript:      cfg.MainScript,
		Profiles:        cfg.Profiles,
		WorkDirURI:      cfg.WorkDirPrefix,
		OutputDirURI:    cfg.OutputDirPrefix,
		InternalTESBase: cfg.InternalTESBase,
		S3Endpoint:      cfg.S3Endpoint,
		S3Region:        cfg.S3Region,
		WorkflowParams:  workflowParams,
		RunnerToken:     os.Getenv(runnerauth.EnvToken),
		CO2Footprint:    co2Preset,
	}

	gen, err := adapter.GenerateNextflowConfig(nfCfg)
	if err != nil {
		return fmt.Errorf("generate nextflow config: %w", err)
	}

	// Write config files to /workspace.
	workspaceDir := "/workspace"
	if err := os.MkdirAll(workspaceDir, 0755); err != nil {
		return fmt.Errorf("create workspace: %w", err)
	}
	if err := adapter.WriteConfigFiles(workspaceDir, gen); err != nil {
		return fmt.Errorf("write config files: %w", err)
	}
	if err := adapter.WriteAuthConfig(adapter.RunnerAuthConfigPath, gen); err != nil {
		return err
	}

	log.Info("generated nextflow config",
		"config_file", workspaceDir+"/nextflow.config",
		"cli_args", gen.CLIArgs,
	)

	if co2Preset != nil {
		// the plugin writes its files there, not to s3:// (Path.of)
		if err := os.MkdirAll(nfengine.CO2FootprintDir, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", nfengine.CO2FootprintDir, err)
		}
		log.Info("nf-co2footprint preset", "location", co2Preset.Location, "pue", co2Preset.PUE, "machine_type", co2Preset.MachineType)
	}

	// Create run log file.
	logFile, err := os.Create(workspaceDir + "/run.log")
	if err != nil {
		return fmt.Errorf("create run log: %w", err)
	}
	defer logFile.Close()

	// Execute Nextflow.
	nfCmd := exec.CommandContext(ctx, "nextflow", gen.CLIArgs...)
	nfCmd.Dir = workspaceDir
	nfCmd.Env = nextflowEnv(os.Environ(), pluginsAllowed)
	if pluginsAllowed != os.Getenv("NXF_PLUGINS_ALLOWED") {
		log.Info("nextflow plugins allowed", "plugins", pluginsAllowed)
	}

	// Tee stdout/stderr to both the log file and our stdout.
	multiOut := io.MultiWriter(os.Stdout, logFile)
	multiErr := io.MultiWriter(os.Stderr, logFile)
	nfCmd.Stdout = multiOut
	nfCmd.Stderr = multiErr

	log.Info("executing nextflow", "cmd", "nextflow "+strings.Join(gen.CLIArgs, " "))

	run := func() error {
		return runWithRunLogUploads(ctx, runLogTarget{
			Endpoint: cfg.S3Endpoint, Bucket: cfg.S3Bucket, Region: cfg.S3Region,
			RunID: cfg.RunID, Key: cfg.RunLogKey, Path: workspaceDir + "/run.log",
		}, log, nfCmd.Run)
	}
	// after the run log, whatever Nextflow's outcome
	nfErr := withCO2Upload(run, co2Preset != nil, func() {
		uploadCO2Footprint(ctx, cfg, nfengine.CO2FootprintDir, log)
	})()

	if nfErr != nil {
		return fmt.Errorf("nextflow execution failed: %w", nfErr)
	}

	log.Info("nextflow runner completed successfully", "run_id", cfg.RunID)
	return nil
}

// resolveRuntime resolves the runtime of a Nextflow version with the plugin
// pins of the runner image, if it sets any (nfengine.EnvPluginPins).
func resolveRuntime(version string, getenv func(string) string) (nfengine.Runtime, error) {
	runtime, err := nfengine.ResolveRuntime(version)
	if err != nil {
		return nfengine.Runtime{}, err
	}
	return runtime.WithPluginPins(getenv(nfengine.EnvPluginPins))
}

// nxfHome is the NXF_HOME of Nextflow in the runner (nfengine.Home).
const nxfHome = nfengine.Home

// nextflowEnv is the environment of Nextflow: the runner's own, with
// NXF_HOME, plain logs and NXF_PLUGINS_ALLOWED from optionalPluginsAllowed
// in place of the runner's values. An empty pluginsAllowed keeps the
// runner's NXF_PLUGINS_ALLOWED as it is, set but empty included.
func nextflowEnv(environ []string, pluginsAllowed string) []string {
	// The runner's list (non-empty) is always replaced, also by an empty
	// one: optionalPluginsAllowed may have removed every plugin of it, and
	// an empty list allows none, never the removed ones.
	replace := pluginsAllowed != ""
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "NXF_PLUGINS_ALLOWED="); ok && strings.TrimSpace(v) != "" {
			replace = true
		}
	}
	env := make([]string, 0, len(environ)+3)
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if k == "NXF_HOME" || k == "NXF_ANSI_LOG" || (k == "NXF_PLUGINS_ALLOWED" && replace) {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "NXF_HOME="+nxfHome, "NXF_ANSI_LOG=false")
	if replace {
		env = append(env, "NXF_PLUGINS_ALLOWED="+pluginsAllowed)
	}
	return env
}

// runCO2Preset returns the run's nf-co2footprint preset (nfengine.
// EnvCO2Preset; nil: none), checked again here. A run with a preset needs
// the plugin in allowed (from optionalPluginsAllowed, whose notes say why
// it isn't): it fails rather than run without the footprint it asked for.
func runCO2Preset(getenv func(string) string, allowed string, notes []string) (*nfengine.CO2Preset, error) {
	raw := getenv(nfengine.EnvCO2Preset)
	if raw == "" {
		return nil, nil
	}
	preset, err := nfengine.ParseCO2Preset(raw)
	if err != nil {
		return nil, fmt.Errorf("co2footprint preset: %w", err)
	}
	if !slices.Contains(strings.Split(allowed, ","), nfengine.PluginCO2Footprint) {
		why := "not allowed"
		if len(notes) > 0 {
			why = strings.Join(notes, "; ")
		}
		return nil, fmt.Errorf("co2footprint preset: %s: %s", nfengine.PluginCO2Footprint, why)
	}
	return &preset, nil
}

// optionalPluginsAllowed returns NXF_PLUGINS_ALLOWED for Nextflow: the
// runner's own (set by Conquest) with each optional plugin of the runtime
// that Conquest asks for (nfengine.EnvOptionalPlugins) and that the image
// carries in its pinned version, as <NXF_PLUGINS_DIR>/<id>-<version>, with
// NXF_PLUGINS_DIR absolute and outside NXF_HOME. NXF_PLUGINS_ALLOWED
// names plugins, not versions: the workflow's configuration picks the
// version, and only the pinned one is the image's. home is the
// NXF_HOME that Nextflow gets (nxfHome). notes say why a plugin that was
// asked for isn't allowed. Without an allow list, Nextflow allows every
// plugin, and the list stays empty.
func optionalPluginsAllowed(runtime nfengine.Runtime, getenv func(string) string, home string) (string, []string) {
	base := strings.TrimSpace(getenv("NXF_PLUGINS_ALLOWED"))
	asked := strings.TrimSpace(getenv(nfengine.EnvOptionalPlugins))
	if base == "" {
		if asked == "" {
			return "", nil
		}
		return "", []string{"no NXF_PLUGINS_ALLOWED list: " + asked + " left to Nextflow's default"}
	}
	// Optional plugins in the image's own list are removed: they come only
	// as Conquest asks, pinned and bundled (an image list naming one would
	// let a run without a preset load it, in any version).
	var allowed []string
	var notes []string
	for _, id := range strings.Split(base, ",") {
		id = strings.TrimSpace(id)
		if slices.Contains(nfengine.OptionalPluginIDs, id) {
			notes = append(notes, id+" removed from the image's NXF_PLUGINS_ALLOWED: optional plugins come only as Conquest asks")
			continue
		}
		if id != "" {
			allowed = append(allowed, id)
		}
	}
	for _, id := range strings.Split(asked, ",") {
		id = strings.TrimSpace(id)
		if id == "" || slices.Contains(allowed, id) {
			continue
		}
		p, ok := runtime.OptionalPlugin(id)
		if !ok {
			notes = append(notes, fmt.Sprintf("%s is no optional plugin of Nextflow %s", id, runtime.Version))
			continue
		}
		if err := bundled(p, getenv("NXF_PLUGINS_DIR"), home); err != nil {
			notes = append(notes, fmt.Sprintf("%s: %v", p.Identifier(), err))
			continue
		}
		allowed = append(allowed, id)
	}
	return strings.Join(allowed, ","), notes
}

// bundled checks that the image carries plugin p in dir (NXF_PLUGINS_DIR),
// an absolute directory outside home (NXF_HOME).
func bundled(p nfengine.Plugin, dir, home string) error {
	if dir == "" || !filepath.IsAbs(dir) {
		return fmt.Errorf("NXF_PLUGINS_DIR %q is not an absolute directory of the image", dir)
	}
	if rel, err := filepath.Rel(filepath.Clean(home), filepath.Clean(dir)); err == nil &&
		rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("NXF_PLUGINS_DIR %s is inside NXF_HOME %s, which runner pods replace", dir, home)
	}
	path := filepath.Join(dir, p.ID+"-"+p.Version)
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		return fmt.Errorf("the image doesn't carry it (no directory %s)", path)
	}
	for _, m := range []string{"classes/META-INF/MANIFEST.MF", "META-INF/MANIFEST.MF"} {
		b, err := os.ReadFile(filepath.Join(path, m))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(line) == "Plugin-Version: "+p.Version {
				return nil
			}
		}
	}
	return fmt.Errorf("the image doesn't carry it (no manifest with Plugin-Version %s in %s)", p.Version, path)
}

func pluginIdentifiers(plugins []nfengine.Plugin) []string {
	ids := make([]string, len(plugins))
	for i, p := range plugins {
		ids[i] = p.Identifier()
	}
	return ids
}
