package runfiles

import (
	"path"
	"regexp"
)

// Keys (relative to a run's root) whose base name is the same for every
// task: remote tasks' provenance and usage records, and task logs.
var (
	// outputs/<kind>/<task ID>/attempt-<NNN>.json (package provenance)
	taskRecordKey = regexp.MustCompile(`^outputs/(provenance|usage)/([^/]+)/(attempt-[0-9]{3,}\.json)$`)
	// logs/tasks/<task ID>/attempt-<NNN>/<file> (storage.TaskLogKey)
	taskLogKey = regexp.MustCompile(`^logs/tasks/([^/]+)/(attempt-[0-9]{3,})/([^/]+)$`)
)

// downloadName is the file name a run file downloads under, for rel, a key
// relative to the run's root: records and task logs that every task stores
// under the same base name get the run and task ID in front, e.g.
// <run ID>_<task ID>_provenance_attempt-000.json for
// outputs/provenance/<task ID>/attempt-000.json and
// <run ID>_<task ID>_attempt-000_executor-0.stdout.log for
// logs/tasks/<task ID>/attempt-000/executor-0.stdout.log
// (generic-issues#211); every other key keeps its base name. The name is
// not escaped: contentDisposition does that.
func downloadName(runID, rel string) string {
	if m := taskRecordKey.FindStringSubmatch(rel); m != nil {
		return runID + "_" + m[2] + "_" + m[1] + "_" + m[3]
	}
	if m := taskLogKey.FindStringSubmatch(rel); m != nil {
		return runID + "_" + m[1] + "_" + m[2] + "_" + m[3]
	}
	return path.Base(rel)
}
