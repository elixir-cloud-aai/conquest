package adapter

import (
	"slices"
	"testing"

	nfengine "github.com/anuragxxd/conquest/internal/engine/nextflow"
)

func TestNextflowPipelineArgs(t *testing.T) {
	tests := []struct {
		name       string
		repoURL    string
		mainScript string
		want       []string
		wantErr    bool
	}{
		{
			name:    "repository default main script",
			repoURL: "https://github.com/org/repo",
			want:    []string{"https://github.com/org/repo"},
		},
		{
			name:       "main script in a subfolder",
			repoURL:    "https://github.com/scorreard/steers_test",
			mainScript: "steers_fastqc/main.nf",
			want:       []string{"scorreard/steers_test/steers_fastqc/main.nf", "-hub", "github"},
		},
		{
			name:       "main script at the root",
			repoURL:    "https://github.com/org/repo.git",
			mainScript: "pipeline.nf",
			want:       []string{"org/repo/pipeline.nf", "-hub", "github"},
		},
		{
			name:       "leading ./ dropped",
			repoURL:    "https://github.com/org/repo",
			mainScript: "./sub/main.nf",
			want:       []string{"org/repo/sub/main.nf", "-hub", "github"},
		},
		{
			name:       "path traversal",
			repoURL:    "https://github.com/org/repo",
			mainScript: "../main.nf",
			wantErr:    true,
		},
		{
			name:       "not a Nextflow script",
			repoURL:    "https://github.com/org/repo",
			mainScript: "nextflow.config",
			wantErr:    true,
		},
		{
			name:       "not a GitHub repository",
			repoURL:    "https://gitlab.com/org/repo",
			mainScript: "main.nf",
			wantErr:    true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := nextflowPipelineArgs(tt.repoURL, tt.mainScript)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// Nextflow before 26.04 checks the repository's default main script
// (main.nf) before it clones and ignores -main-script for that check
// (nextflow-io/nextflow#4465), so a main script in a subfolder must go
// into the project name instead.
func TestGenerateNextflowConfig_MainScriptInProjectName(t *testing.T) {
	runtime, err := nfengine.ResolveRuntime("25.10.4")
	if err != nil {
		t.Fatalf("unexpected runtime error: %v", err)
	}

	gen, err := GenerateNextflowConfig(NextflowRunConfig{
		RunID:           "019d1234",
		Runtime:         runtime,
		RepoURL:         "https://github.com/scorreard/steers_test",
		Revision:        "254b8c4be39072657e8bda884a3867d6770f0fdd",
		MainScript:      "steers_fastqc/main.nf",
		WorkDirURI:      "s3://bucket/work/",
		InternalTESBase: "http://conquest.svc/internal/runs/019d1234",
		S3Endpoint:      "http://minio:9000",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := []string{"run", "scorreard/steers_test/steers_fastqc/main.nf", "-hub", "github", "-r", "254b8c4be39072657e8bda884a3867d6770f0fdd"}
	if len(gen.CLIArgs) < len(want) || !slices.Equal(gen.CLIArgs[:len(want)], want) {
		t.Fatalf("CLI args = %q, want prefix %q", gen.CLIArgs, want)
	}
	if slices.Contains(gen.CLIArgs, "-main-script") {
		t.Fatalf("CLI args must not pass -main-script: %q", gen.CLIArgs)
	}
}

func TestGenerateNextflowConfig_RejectsInvalidMainScript(t *testing.T) {
	runtime, err := nfengine.ResolveRuntime("25.10.4")
	if err != nil {
		t.Fatalf("unexpected runtime error: %v", err)
	}

	_, err = GenerateNextflowConfig(NextflowRunConfig{
		RunID:      "019d1234",
		Runtime:    runtime,
		RepoURL:    "https://github.com/org/repo",
		Revision:   "a3f5c8e1b2d4f6a8c0e2d4f6a8b0c2d4e6f8a0b2",
		MainScript: "../../etc/main.nf",
	})
	if err == nil {
		t.Fatal("expected error for a main script outside the repository")
	}
}
