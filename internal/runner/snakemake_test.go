package runner

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestBuildSnakemakeArgs_InsertsDoubleDashBeforeTargets(t *testing.T) {
	args := buildSnakemakeArgs(SnakemakeConfig{
		Jobs:          2,
		Snakefile:     "workflow/Snakefile",
		Directory:     ".test",
		Targets:       []string{"results/report.html", "results/extra.txt"},
		DefaultDiskMB: 8192,
	}, "workflow/config.json")

	var foundDoubleDash bool
	for i := 0; i < len(args); i++ {
		if args[i] != "--" {
			continue
		}
		foundDoubleDash = true
		if i+2 >= len(args) {
			t.Fatalf("targets missing after --: %v", args)
		}
		if args[i+1] != "results/report.html" || args[i+2] != "results/extra.txt" {
			t.Fatalf("unexpected targets after --: %v", args[i+1:])
		}
		break
	}

	if !foundDoubleDash {
		t.Fatalf("args missing -- before targets: %v", args)
	}
}

func TestBuildSnakemakeArgs_OmitsDoubleDashWithoutTargets(t *testing.T) {
	args := buildSnakemakeArgs(SnakemakeConfig{Jobs: 1, DefaultDiskMB: 8192}, "")
	for _, arg := range args {
		if arg == "--" {
			t.Fatalf("unexpected -- without targets: %v", args)
		}
	}
}

// envValue returns the value of key in env as exec.Cmd uses it: the last
// entry wins.
func envValue(env []string, key string) (string, bool) {
	value, found := "", false
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			value, found = v, true
		}
	}
	return value, found
}

func TestSnakemakeEnv_FixesPythonHashSeed(t *testing.T) {
	// A job cache recognises a repeated Snakemake job only if its command is
	// the same in every run; Snakemake builds some commands from sets.
	base := []string{"PATH=/usr/bin", "PYTHONHASHSEED=random"}
	env := snakemakeEnv(base, SnakemakeConfig{RunID: "r1"}, "/workspace/workflow", "/workspace/workflow", "/workspace/workflow/.idx")

	if got, ok := envValue(env, "PYTHONHASHSEED"); !ok || got != "0" {
		t.Fatalf("PYTHONHASHSEED = %q (set: %v), want 0", got, ok)
	}
	if got, _ := envValue(env, "PATH"); got != "/usr/bin" {
		t.Fatalf("runner environment not kept: PATH = %q", got)
	}
	if got, _ := envValue(env, "CONQUEST_RUN_ID"); got != "r1" {
		t.Fatalf("CONQUEST_RUN_ID = %q, want r1", got)
	}
	if base[1] != "PYTHONHASHSEED=random" {
		t.Fatalf("base environment modified: %v", base)
	}
}

func TestSnakemakeEnv_MakesSetOrderStable(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}
	env := snakemakeEnv(os.Environ(), SnakemakeConfig{}, t.TempDir(), t.TempDir(), "")
	script := `print(",".join({"mtime", "params", "input", "software-env", "code"}))`
	var first string
	for i := 0; i < 5; i++ {
		cmd := exec.Command(python, "-c", script)
		cmd.Env = env
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("python3: %v", err)
		}
		if i == 0 {
			first = string(out)
		} else if string(out) != first {
			t.Fatalf("set order differs between processes: %q vs %q", first, out)
		}
	}
}
