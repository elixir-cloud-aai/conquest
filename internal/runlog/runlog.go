// Package runlog holds the setting of how often runners upload the run
// log while the workflow engine runs, shared by the server, which passes
// it on to runner Jobs, and the runners (generic-issues#205).
package runlog

import (
	"fmt"
	"strings"
	"time"
)

// EnvInterval is how often runners upload the run log while the engine
// runs: a Go duration of at least MinInterval, or 0 for only once at the
// end.
const EnvInterval = "CONQUEST_RUN_LOG_INTERVAL"

// DefaultInterval is the interval without EnvInterval.
const DefaultInterval = 30 * time.Second

// MinInterval is the shortest interval: each upload sends the whole log.
const MinInterval = time.Second

// ParseInterval parses a value of EnvInterval; "" gives DefaultInterval.
func ParseInterval(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return DefaultInterval, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || (d != 0 && d < MinInterval) {
		return 0, fmt.Errorf("%s must be a duration of at least %s such as 30s (0: only at the end), got %q",
			EnvInterval, MinInterval, v)
	}
	return d, nil
}
