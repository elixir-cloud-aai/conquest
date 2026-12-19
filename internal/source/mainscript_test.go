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
