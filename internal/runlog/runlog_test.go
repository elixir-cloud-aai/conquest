package runlog

import (
	"testing"
	"time"
)

func TestParseInterval(t *testing.T) {
	for v, want := range map[string]time.Duration{
		"": DefaultInterval, "0": 0, "0s": 0, "10s": 10 * time.Second, " 2m ": 2 * time.Minute, "1s": time.Second,
	} {
		if got, err := ParseInterval(v); err != nil || got != want {
			t.Errorf("%q: %s, %v; want %s", v, got, err, want)
		}
	}
	for _, bad := range []string{"nope", "-1s", "10", "500ms", "1ns"} {
		if _, err := ParseInterval(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}
