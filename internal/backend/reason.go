package backend

import "errors"

// DetailFailureReason is the key, in a task's backend details, of why the
// task ended other than COMPLETE, fit for the run's owner: no addresses,
// credentials or response bodies. The dispatcher writes it when a
// submission fails, the reconciler from BackendStatus.FailureReason.
const DetailFailureReason = "failure_reason"

// OwnerReasoner is an error that says what a task's owner may read about
// it; its Error may say more, for the server log.
type OwnerReasoner interface {
	OwnerReason() string
}

// OwnerReason returns what a task's owner may read about err: the
// OwnerReason of the first error in its chain that has one, "internal
// error" otherwise.
func OwnerReason(err error) string {
	var r OwnerReasoner
	if errors.As(err, &r) {
		return r.OwnerReason()
	}
	return "internal error"
}
