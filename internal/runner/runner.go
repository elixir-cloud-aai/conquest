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
		"NXF_HOME=/.nextflow",
		"NXF_ANSI_LOG=false",
	)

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

func pluginIdentifiers(plugins []nfengine.Plugin) []string {
	ids := make([]string, len(plugins))
	for i, p := range plugins {
		ids[i] = p.Identifier()
	}
	return ids
}
