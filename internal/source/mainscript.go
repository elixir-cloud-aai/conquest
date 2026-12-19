package source

import (
	"fmt"
	"regexp"
	"strings"
)

// maxMainScriptLen bounds workflow_engine_parameters.main_script.
const maxMainScriptLen = 255

// mainScriptSegment is one path segment of a Nextflow main script.
var mainScriptSegment = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// NormalizeMainScript drops leading "./" from a Nextflow main script path
// and validates the rest with ValidateMainScript.
func NormalizeMainScript(p string) (string, error) {
	if len(p) > maxMainScriptLen {
		return "", fmt.Errorf("main_script must be at most %d characters", maxMainScriptLen)
	}
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	if err := ValidateMainScript(p); err != nil {
		return "", err
	}
	return p, nil
}

// ValidateMainScript checks a Nextflow main script path from
// workflow_engine_parameters.main_script: a relative path inside the
// repository, segments of letters, digits, '.', '_' and '-' separated by
// '/', no '.' or '..' segment, ending in ".nf". Nextflow resolves it
// against its clone of the repository, so it must not leave it.
func ValidateMainScript(p string) error {
	if p == "" {
		return fmt.Errorf("main_script must not be empty")
	}
	if len(p) > maxMainScriptLen {
		return fmt.Errorf("main_script must be at most %d characters", maxMainScriptLen)
	}
	if !strings.HasSuffix(p, ".nf") || p == ".nf" || strings.HasSuffix(p, "/.nf") {
		return fmt.Errorf("main_script must be a Nextflow script ending in .nf (got %q)", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." || !mainScriptSegment.MatchString(seg) {
			return fmt.Errorf("main_script must be a relative path inside the repository, with segments of letters, digits, '.', '_' and '-' (got %q)", p)
		}
	}
	return nil
}
