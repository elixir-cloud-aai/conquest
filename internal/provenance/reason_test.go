package provenance

import (
	"strings"
	"testing"

	"github.com/anuragxxd/conquest/internal/backend"
	"github.com/anuragxxd/conquest/internal/domain"
)

// Task logs say why a task failed: the owner-safe failure reason and the
// endpoint's system log lines.
func TestDescribeTaskSaysWhyATaskFailed(t *testing.T) {
	a, _ := setup(t, &endpoint{})

	// never submitted: no remote task, no URI
	unsubmitted := remoteTask()
	unsubmitted.BackendRef, unsubmitted.State = "", domain.StateSystemError
	unsubmitted.BackendState = state(t, map[string]any{
		backend.DetailFailureReason: "submission failed: endpoint protes outcome unknown: HTTP 502",
	})
	uri, logs, _, _ := a.DescribeTask(unsubmitted)
	want := "state: SYSTEM_ERROR|endpoint: protes|reason: submission failed: endpoint protes outcome unknown: HTTP 502"
	if uri != "" || strings.Join(logs, "|") != want {
		t.Errorf("unsubmitted: %q %q, want no URI and %q", uri, logs, want)
	}

	// ran at the endpoint: its system log lines, before the provenance note
	failed := remoteTask()
	failed.State = domain.StateExecutorError
	failed.BackendState = state(t, map[string]any{
		"reason":        "remote EXECUTOR_ERROR",
		"system_logs":   []any{"pod tes-1 failed", "ImagePullBackOff"},
		DetailError:     "endpoint unreachable",
		"remote_state":  "EXECUTOR_ERROR",
		"endpoint":      "protes",
		"pod_name":      "unused",
		"executor_logs": nil,
	})
	_, logs, _, _ = a.DescribeTask(failed)
	want = "state: EXECUTOR_ERROR|endpoint: protes|remote task: JT1|endpoint log: pod tes-1 failed|endpoint log: ImagePullBackOff|provenance not attached: endpoint unreachable"
	if strings.Join(logs, "|") != want {
		t.Errorf("failed: %q, want %q", logs, want)
	}

	// no backend took it (every candidate refused, or routing allowed none)
	unrouted := &domain.Task{TaskID: "t", State: domain.StateSystemError, BackendState: state(t, map[string]any{
		backend.DetailFailureReason: "submission failed after 20 attempts: no backend accepted the task: endpoint protes refused: HTTP 403",
	})}
	uri, logs, _, _ = a.DescribeTask(unrouted)
	want = "state: SYSTEM_ERROR|endpoint: none|reason: submission failed after 20 attempts: no backend accepted the task: endpoint protes refused: HTTP 403"
	if uri != "" || strings.Join(logs, "|") != want {
		t.Errorf("unrouted: %q %q, want %q", uri, logs, want)
	}

	// a stored line that isn't a string is skipped, not shown as garbage
	odd := remoteTask()
	odd.BackendState = state(t, map[string]any{"system_logs": []any{"ok", 3, map[string]any{"x": 1}}, backend.DetailFailureReason: 7})
	if _, logs, _, _ := a.DescribeTask(odd); strings.Join(logs, "|") != "state: COMPLETE|endpoint: protes|remote task: JT1|endpoint log: ok" {
		t.Errorf("odd details: %q", logs)
	}
}
