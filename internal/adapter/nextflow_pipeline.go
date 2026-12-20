package adapter

import (
	"fmt"
	"strings"

	"github.com/anuragxxd/conquest/internal/source"
)

// nextflowPipelineArgs returns the pipeline argument of `nextflow run`,
// followed by any options it needs.
//
// Without a main script it is the repository URL. With one, it is the
// project name with the script's path appended (<org>/<repo>/<path>.nf)
// and `-hub github`, instead of the URL and -main-script: Nextflow before
// 26.04 checks that the repository's default main script (main.nf, or the
// manifest's mainScript) exists before it clones, ignoring -main-script
// (nextflow-io/nextflow#4465, fixed by nextflow-io/nextflow#6602 in
// 26.04.0), so a script anywhere else fails with "Remote resource not
// found". A main script in the project name is checked instead, on every
// supported version. The repository's revision and URL stay the same.
//
// PrepareRun already refuses an invalid main script with a 400; the
// runner checks it again on purpose, as it gets the value from its own
// command line.
func nextflowPipelineArgs(repoURL, mainScript string) ([]string, error) {
	if mainScript == "" {
		return []string{repoURL}, nil
	}
	mainScript, err := source.NormalizeMainScript(mainScript)
	if err != nil {
		return nil, err
	}
	normalized, err := source.ValidateGitHubURL(repoURL)
	if err != nil {
		return nil, err
	}
	project := strings.TrimPrefix(normalized, "https://github.com/")
	return []string{fmt.Sprintf("%s/%s", project, mainScript), "-hub", "github"}, nil
}
