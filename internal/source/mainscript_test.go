package source

import (
	"strings"
	"testing"
)

func TestValidateMainScript(t *testing.T) {
	valid := []string{
		"main.nf",
		"pipeline.nf",
		"steers_fastqc/main.nf",
		"a/b-c_d.1/x.nf",
		".github/x.nf",
	}
	for _, p := range valid {
		if err := ValidateMainScript(p); err != nil {
			t.Errorf("ValidateMainScript(%q) unexpected error: %v", p, err)
		}
	}

	invalid := []string{
		"",
		"/abs/main.nf",
		"../main.nf",
		"a/../main.nf",
		"a/..",
		"./main.nf",
		"a/./main.nf",
		"a//main.nf",
		"a/",
		"main.nxf",
		"main.groovy",
		"nextflow.config",
		`a\main.nf`,
		"a b/main.nf",
		"a/main.nf?x=1",
		"a/main.nf\n",
		".nf",
		strings.Repeat("a", 512) + ".nf",
	}
	for _, p := range invalid {
		if err := ValidateMainScript(p); err == nil {
			t.Errorf("ValidateMainScript(%q) expected error", p)
		}
	}
}

func TestNormalizeMainScript(t *testing.T) {
	for in, want := range map[string]string{
		"main.nf":           "main.nf",
		"./main.nf":         "main.nf",
		"././sub/main.nf":   "sub/main.nf",
		"workflows/qc/x.nf": "workflows/qc/x.nf",
	} {
		got, err := NormalizeMainScript(in)
		if err != nil || got != want {
			t.Errorf("NormalizeMainScript(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"./", "./../main.nf", ".//main.nf", "./main.groovy", strings.Repeat("./", 200) + "main.nf"} {
		if _, err := NormalizeMainScript(in); err == nil {
			t.Errorf("NormalizeMainScript(%q) expected error", in)
		}
	}
}
