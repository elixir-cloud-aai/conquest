package routing

// ownerError is a routing error with what the run's owner may read about
// it (backend.OwnerReasoner); Error may say more, for the server log.
type ownerError struct {
	error
	reason string
}

func (e *ownerError) OwnerReason() string { return e.reason }

func (e *ownerError) Unwrap() error { return e.error }
