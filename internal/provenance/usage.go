package provenance

import "encoding/json"

// Keys of the usage outcome in a task's backend details.
const (
	// DetailUsageKey is the stored record's key, relative to the run's root.
	DetailUsageKey = "usage"
	// DetailUsageError says why no record was attached; unset where the
	// endpoint has none.
	DetailUsageError = "usage_error"
	// DetailUsageDigest is the SHA-256 (hex) of the record as stored (see
	// DetailDigest).
	DetailUsageDigest = "usage_sha256"
)

// usageRecord is the record of the resources that a task used (GET
// <endpoint>/tasks/<id>/usage, a proTES extension): run time, requested
// resources times run time, and estimated energy and emissions. proTES
// stores it before the task's final state, so that it is there when the
// task is seen to end; a 404 is final, not "not yet".
var usageRecord = kind{
	name: "usage", prefix: "outputs/usage/", detailKey: DetailUsageKey, detailError: DetailUsageError, detailDigest: DetailUsageDigest,
	optional: true, read: Endpoint.Usage, valid: isUsageOf,
}

// isUsageOf reports whether body is a JSON object that names the remote
// task, so that no other JSON answer is stored as its usage.
func isUsageOf(body []byte, remoteTaskID string) bool {
	var r struct {
		TaskID string `json:"task_id"`
	}
	return json.Unmarshal(body, &r) == nil && r.TaskID == remoteTaskID
}
