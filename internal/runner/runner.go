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
	pluginsAllowed, notes := optionalPluginsAllowed(runtime, os.Getenv)
	for _, note := range notes {
		log.Warn("nextflow optional plugin not allowed", "reason", note)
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

	// Create run log file.
	logFile, err := os.Create(workspaceDir + "/run.log")
	if err != nil {
		return fmt.Errorf("create run log: %w", err)
	}
	defer logFile.Close()

	// Execute Nextflow.
	nfCmd := exec.CommandContext(ctx, "nextflow", gen.CLIArgs...)
	nfCmd.Dir = workspaceDir
	nfCmd.Env = append(os.Environ(),
		"NXF_HOME="+nxfHome,
		"NXF_ANSI_LOG=false",
	)
	if pluginsAllowed != os.Getenv("NXF_PLUGINS_ALLOWED") {
		// the last value of a duplicate key wins (os/exec)
		nfCmd.Env = append(nfCmd.Env, "NXF_PLUGINS_ALLOWED="+pluginsAllowed)
		log.Info("nextflow plugins allowed", "plugins", pluginsAllowed)
	}

	// Tee stdout/stderr to both the log file and our stdout.
	multiOut := io.MultiWriter(os.Stdout, logFile)
	multiErr := io.MultiWriter(os.Stderr, logFile)
	nfCmd.Stdout = multiOut
	nfCmd.Stderr = multiErr

	log.Info("executing nextflow", "cmd", "nextflow "+strings.Join(gen.CLIArgs, " "))

	nfErr := runWithRunLogUploads(ctx, runLogTarget{
		Endpoint: cfg.S3Endpoint, Bucket: cfg.S3Bucket, Region: cfg.S3Region,
		RunID: cfg.RunID, Key: cfg.RunLogKey, Path: workspaceDir + "/run.log",
	}, log, nfCmd.Run)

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

// nxfHome is the NXF_HOME of Nextflow in the runner; runner pods mount an
// empty volume there (internal/backend/k8s), so nothing an image installs
// below it reaches Nextflow.
const nxfHome = "/.nextflow"

// optionalPluginsAllowed returns NXF_PLUGINS_ALLOWED for Nextflow: the
// runner's own (set by Conquest) with each optional plugin of the runtime
// that Conquest asks for (nfengine.EnvOptionalPlugins) and that the image
// carries in its pinned version, as <NXF_PLUGINS_DIR>/<id>-<version>, with
// NXF_PLUGINS_DIR absolute and outside NXF_HOME. Only a version the image
// carries is allowed, never one Nextflow would download. notes say why a
// plugin that was asked for isn't allowed. Without an allow list, Nextflow
// allows every plugin, and the list stays empty.
func optionalPluginsAllowed(runtime nfengine.Runtime, getenv func(string) string) (string, []string) {
	base := strings.TrimSpace(getenv("NXF_PLUGINS_ALLOWED"))
	asked := strings.TrimSpace(getenv(nfengine.EnvOptionalPlugins))
	if asked == "" || base == "" {
		return base, nil
	}
	allowed := strings.Split(base, ",")
	var notes []string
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
		if err := bundled(p, getenv); err != nil {
			notes = append(notes, fmt.Sprintf("%s: %v", p.Identifier(), err))
			continue
		}
		allowed = append(allowed, id)
	}
	return strings.Join(allowed, ","), notes
}

// bundled checks that the image carries plugin p in NXF_PLUGINS_DIR, an
// absolute directory outside NXF_HOME.
func bundled(p nfengine.Plugin, getenv func(string) string) error {
	dir := getenv("NXF_PLUGINS_DIR")
	if dir == "" || !filepath.IsAbs(dir) {
		return fmt.Errorf("NXF_PLUGINS_DIR %q is not an absolute directory of the image", dir)
	}
	home := getenv("NXF_HOME")
	if home == "" {
		home = nxfHome
	}
	if rel, err := filepath.Rel(filepath.Clean(home), filepath.Clean(dir)); err == nil &&
		(rel == "." || !strings.HasPrefix(rel, "..")) {
		return fmt.Errorf("NXF_PLUGINS_DIR %s is inside NXF_HOME %s, which runner pods replace", dir, home)
	}
	path := filepath.Join(dir, p.ID+"-"+p.Version)
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		return fmt.Errorf("the image doesn't carry it (no directory %s)", path)
	}
	return nil
}

func pluginIdentifiers(plugins []nfengine.Plugin) []string {
	ids := make([]string, len(plugins))
	for i, p := range plugins {
		ids[i] = p.Identifier()
	}
	return ids
}
