package provenance

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

const usage = `{"task_id":"JT1","wall_seconds":60,"cpu_core_seconds":120,"footprint":null}`

const usageKey = "outputs/usage/task-1/attempt-002.json"

func TestAttachStoresUsageNextToProvenance(t *testing.T) {
	ep := &endpoint{
		answers: []answer{{body: record, status: http.StatusOK}},
		usage:   answer{body: usage, status: http.StatusOK},
	}
	a, objs := setup(t, ep)
	st := ended(t, a, remoteTask())
	if got := objs.put["run-bucket/v1/workflow-runs/run-1/"+usageKey]; got != usage || len(objs.put) != 2 {
		t.Errorf("stored %v, want provenance and usage", objs.put)
	}
	if st.Details[DetailUsageKey] != usageKey || st.Details[DetailUsageError] != nil || st.Details[DetailKey] == nil {
		t.Errorf("details %v", st.Details)
	}
	if strings.Join(ep.askedUsage, ",") != "JT1" {
		t.Errorf("asked %v", ep.askedUsage)
	}
}

// An endpoint without usage is asked once and leaves no trace; other
// failures are noted, without the cause. Provenance is attached anyway.
func TestAttachUsageFailures(t *testing.T) {
	const notARecord = "endpoint's usage is not a record of the task"
	for name, tc := range map[string]struct {
		usage answer
		want  any
		asked int
	}{
		"not found":       {answer{status: http.StatusNotFound}, nil, 1},
		"not allowed":     {answer{status: http.StatusMethodNotAllowed}, nil, 1},
		"not implemented": {answer{status: http.StatusNotImplemented}, nil, 1},
		"forbidden":       {answer{status: http.StatusForbidden}, "endpoint refused the usage request (HTTP 403)", 1},
		"redirect":        {answer{status: http.StatusFound}, "endpoint refused the usage request (HTTP 302)", 1},
		"server error":    {answer{status: http.StatusBadGateway}, "endpoint failed to give the usage (HTTP 502)", 2},
		"unreachable":     {answer{err: errors.New("dial tcp 10.0.0.1")}, "endpoint unreachable", 2},
		"not JSON":        {answer{body: "<html>", status: http.StatusOK}, "endpoint's usage is not JSON", 1},
		"too large":       {answer{body: strings.Repeat(" ", MaxRecord), status: http.StatusOK}, "endpoint's usage is too large", 1},
		"no object":       {answer{body: `[]`, status: http.StatusOK}, notARecord, 1},
		"other JSON":      {answer{body: `{"message":"hi"}`, status: http.StatusOK}, notARecord, 1},
		"other task":      {answer{body: `{"task_id":"JT2"}`, status: http.StatusOK}, notARecord, 1},
	} {
		ep := &endpoint{answers: []answer{{body: record, status: http.StatusOK}}, usage: tc.usage}
		a, objs := setup(t, ep)
		st := ended(t, a, remoteTask())
		if st.Details[DetailUsageError] != tc.want || st.Details[DetailUsageKey] != nil {
			t.Errorf("%s: details %v, want error %v", name, st.Details, tc.want)
		}
		if len(ep.askedUsage) != tc.asked {
			t.Errorf("%s: asked %d times, want %d", name, len(ep.askedUsage), tc.asked)
		}
		if st.Details[DetailKey] == nil || len(objs.put) != 1 {
			t.Errorf("%s: provenance not attached: %v, stored %v", name, st.Details, objs.put)
		}
	}
}

// Provenance and usage are switched on their own.
func TestAttachUsageAndProvenanceSwitches(t *testing.T) {
	for name, tc := range map[string]struct {
		off, usageOff     bool
		provenance, usage int
	}{
		"usage only":      {off: true, usage: 1},
		"provenance only": {usageOff: true, provenance: 1},
	} {
		ep := &endpoint{
			answers: []answer{{body: record, status: http.StatusOK}},
			usage:   answer{body: usage, status: http.StatusOK},
		}
		a, objs := setup(t, ep)
		a.cfg.Off, a.cfg.UsageOff = tc.off, tc.usageOff
		st := ended(t, a, remoteTask())
		if len(ep.asked) != tc.provenance || len(ep.askedUsage) != tc.usage || len(objs.put) != 1 {
			t.Errorf("%s: asked %v, %v, stored %v", name, ep.asked, ep.askedUsage, objs.put)
		}
		if (st.Details[DetailKey] != nil) == tc.off || (st.Details[DetailUsageKey] != nil) == tc.usageOff {
			t.Errorf("%s: details %v", name, st.Details)
		}
	}
}

// hanging never answers before the caller gives up.
type hanging struct{ endpoint }

func (*hanging) Provenance(ctx context.Context, _ string) ([]byte, int, error) {
	<-ctx.Done()
	return nil, 0, ctx.Err()
}

func (*hanging) Usage(ctx context.Context, _ string) ([]byte, int, error) {
	<-ctx.Done()
	return nil, 0, ctx.Err()
}

// Usage adds nothing to the time that a task's end may take.
func TestAttachSharesOneTimeLimit(t *testing.T) {
	a, _ := setup(t, &endpoint{})
	a.endpoints = func(string) (Endpoint, bool) { return &hanging{}, true }
	a.cfg.Timeout = 500 * time.Millisecond
	start := time.Now()
	st := ended(t, a, remoteTask())
	if took := time.Since(start); took >= 2*a.cfg.Timeout {
		t.Errorf("took %s, want about %s", took, a.cfg.Timeout)
	}
	if st.Details[DetailError] != "endpoint unreachable" || st.Details[DetailUsageError] != "endpoint unreachable" {
		t.Errorf("details %v", st.Details)
	}
}

func TestDescribeTaskNamesUsage(t *testing.T) {
	a, _ := setup(t, &endpoint{})
	for details, want := range map[string]struct{ key, logs string }{
		`{"usage":"` + usageKey + `"}`:           {key: usageKey},
		`{"usage_error":"endpoint unreachable"}`: {logs: "|usage not attached: endpoint unreachable"},
		`{"usage":"work/secret"}`:                {}, // never handed out
		`{}`:                                     {},
	} {
		task := remoteTask()
		task.BackendState = json.RawMessage(details)
		_, logs, _, key := a.DescribeTask(task)
		if key != want.key || strings.Join(logs, "|") != "state: COMPLETE|endpoint: protes|remote task: JT1"+want.logs {
			t.Errorf("%s: %q, %q", details, key, logs)
		}
	}
}
