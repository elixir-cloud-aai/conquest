package provenance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"
)

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// The task's details keep the SHA-256 of each record as stored, in
// Conquest's database, out of reach of the run's own code.
func TestAttachKeepsRecordDigests(t *testing.T) {
	ep := &endpoint{
		answers: []answer{{body: record, status: http.StatusOK}},
		usage:   answer{body: usage, status: http.StatusOK},
	}
	a, objs := setup(t, ep)
	st := ended(t, a, remoteTask())
	if got := st.Details[DetailDigest]; got != sha(record) {
		t.Errorf("provenance digest %v, want %s", got, sha(record))
	}
	if got := st.Details[DetailUsageDigest]; got != sha(usage) {
		t.Errorf("usage digest %v, want %s", got, sha(usage))
	}
	for k, v := range objs.put {
		if want := map[string]string{record: sha(record), usage: sha(usage)}[v]; want == "" {
			t.Errorf("unexpected object %s", k)
		}
	}
}

// A record that isn't stored has no digest.
func TestAttachNoDigestWithoutRecord(t *testing.T) {
	ep := &endpoint{
		answers: []answer{{status: http.StatusForbidden}},
		usage:   answer{status: http.StatusNotFound},
	}
	a, _ := setup(t, ep)
	st := ended(t, a, remoteTask())
	if st.Details[DetailDigest] != nil || st.Details[DetailUsageDigest] != nil {
		t.Errorf("details %v, want no digests", st.Details)
	}
}

// RecordDigests hands out a digest only with its record's key, and only
// as 64 lowercase hex digits.
func TestRecordDigests(t *testing.T) {
	a, _ := setup(t, &endpoint{})
	good := sha("x")
	for details, want := range map[string][2]string{
		`{"provenance":"outputs/provenance/task-1/attempt-002.json","provenance_sha256":"` + good + `","usage":"` + usageKey + `","usage_sha256":"` + good + `"}`: {good, good},
		`{"provenance_sha256":"` + good + `","usage_sha256":"` + good + `"}`:                                                                                      {"", ""}, // no records
		`{"usage":"` + usageKey + `","usage_sha256":"not hex"}`:                                                                                                   {"", ""},
		`{"usage":"` + usageKey + `","usage_sha256":"` + good[:63] + `"}`:                                                                                         {"", ""},
		`{"usage":"` + usageKey + `","usage_sha256":"` + "ABCDEF" + good[6:] + `"}`:                                                                               {"", ""},
		`{"usage":"work/secret","usage_sha256":"` + good + `"}`:                                                                                                   {"", ""},
		`{"usage":"` + usageKey + `","usage_sha256":` + "42" + `}`:                                                                                                {"", ""},
		`not json`: {"", ""},
	} {
		task := remoteTask()
		task.BackendState = json.RawMessage(details)
		p, u := a.RecordDigests(task)
		if p != want[0] || u != want[1] {
			t.Errorf("%s: %q, %q; want %q", details, p, u, want)
		}
	}
}
