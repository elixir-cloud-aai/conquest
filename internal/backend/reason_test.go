package backend

import (
	"errors"
	"fmt"
	"testing"
)

type ownerErr struct{}

func (ownerErr) Error() string       { return "endpoint x outcome unknown: HTTP 502: dial 10.0.0.1" }
func (ownerErr) OwnerReason() string { return "endpoint x outcome unknown: HTTP 502" }

func TestOwnerReason(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{ownerErr{}, "endpoint x outcome unknown: HTTP 502"},
		{Retryable(fmt.Errorf("wrapped: %w", ownerErr{})), "endpoint x outcome unknown: HTTP 502"},
		{errors.New("dial tcp 10.0.0.1:443: connection refused"), "internal error"},
	} {
		if got := OwnerReason(tc.err); got != tc.want {
			t.Errorf("OwnerReason(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
