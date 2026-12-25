package runfiles

import (
	"net/http"
	"testing"

	"github.com/anuragxxd/conquest/internal/storage"
)

// Records and task logs that every task stores under the same base name
// download under a name with the run and task (generic-issues#211); other
// keys keep their base name.
func TestDownloadName(t *testing.T) {
	for _, c := range []struct{ runID, rel, want string }{
		{"r1", "outputs/provenance/t1/attempt-000.json", "r1_t1_provenance_attempt-000.json"},
		{"r1", "outputs/usage/t1/attempt-012.json", "r1_t1_usage_attempt-012.json"},
		{"r1", "outputs/provenance/t1/attempt-1000.json", "r1_t1_provenance_attempt-1000.json"},
		{"r1", "logs/tasks/t1/attempt-000/executor-0.stdout.log", "r1_t1_attempt-000_executor-0.stdout.log"},
		{"r1", "logs/tasks/t1/attempt-001/executor-2.stderr.log", "r1_t1_attempt-001_executor-2.stderr.log"},
		// everything else: the base name, as before
		{"r1", "logs/run.log", "run.log"},
		{"r1", "outputs/files/result.txt", "result.txt"},
		{"r1", "outputs/usage/report.json", "report.json"},
		{"r1", "outputs/usage/t1/summary.json", "summary.json"},
		{"r1", "outputs/usage/t1/attempt-0.json", "attempt-0.json"},
		{"r1", "outputs/provenance/t1/x/attempt-000.json", "attempt-000.json"},
		{"r1", "outputs/files/provenance/t1/attempt-000.json", "attempt-000.json"},
		{"r1", "logs/tasks/t1/executor-0.log", "executor-0.log"},
		{"r1", "logs/tasks/t1/attempt-000/sub/executor-0.log", "executor-0.log"},
		{"r1", "logs/tasks/t1/attempt-x/executor-0.log", "executor-0.log"},
	} {
		if got := downloadName(c.runID, c.rel); got != c.want {
			t.Errorf("downloadName(%q, %q) = %q, want %q", c.runID, c.rel, got, c.want)
		}
	}
}

// Task log keys as storage builds them get the run-and-task name, so a
// change of the key format can't silently drop it.
func TestDownloadNameOfTaskLogKey(t *testing.T) {
	rel := storage.TaskLogKey("t1", 2, 1, storage.StreamStderr)
	if got, want := downloadName("r1", rel), "r1_t1_attempt-002_executor-1.stderr.log"; got != want {
		t.Errorf("downloadName(%q) = %q, want %q", rel, got, want)
	}
}

// The name is escaped as any other (RFC 6266): IDs with quotes, non-ASCII
// or control characters can't break the header.
func TestDownloadNameIsEscaped(t *testing.T) {
	got := contentDisposition(downloadName(`r"1`, "outputs/provenance/tä\x01/attempt-000.json"))
	want := `attachment; filename="r\"1_t___provenance_attempt-000.json"; filename*=UTF-8''r%221_t%C3%A4%01_provenance_attempt-000.json`
	if got != want {
		t.Errorf("disposition %q, want %q", got, want)
	}
}

// The presigned URL signs the run-and-task name as the download name.
func TestPresignedProvenanceNamedByRunAndTask(t *testing.T) {
	for _, accept := range []string{"", "application/json"} {
		f := newFixture(t, "conquest")
		f.objects.keys["v1/workflow-runs/"+runID+"/outputs/provenance/t1/attempt-000.json"] = true
		rec := f.getAccept(files+"outputs/provenance/t1/attempt-000.json", "alice", accept)
		if rec.Code != http.StatusFound && rec.Code != http.StatusOK {
			t.Fatalf("Accept %q: %d %s", accept, rec.Code, rec.Body)
		}
		want := `attachment; filename="` + runID + `_t1_provenance_attempt-000.json"`
		if got := f.objects.params[0].Get("response-content-disposition"); got != want {
			t.Errorf("Accept %q: content disposition %q, want %q", accept, got, want)
		}
	}
}

// Inline answers name task logs by run and task in their header.
func TestInlineTaskLogNamedByRunAndTask(t *testing.T) {
	f := inlineFixture(t, "", 0)
	rel := "logs/tasks/t1/attempt-000/executor-0.stdout.log"
	key := "v1/workflow-runs/" + runID + "/" + rel
	f.objects.keys[key] = true
	f.objects.content[key] = []byte("hello\n")
	rec := f.getInline(files+rel+"?inline=1", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", rel, rec.Code, rec.Body)
	}
	want := `attachment; filename="` + runID + `_t1_attempt-000_executor-0.stdout.log"`
	if got := rec.Header().Get("Content-Disposition"); got != want {
		t.Errorf("Content-Disposition %q, want %q", got, want)
	}
}

// Both endpoints escape the run-and-task name: a task ID with a quote and
// non-ASCII characters can't break the header of the presigned URL or of
// the inline answer.
func TestEndpointsEscapeRunAndTaskName(t *testing.T) {
	rel := "outputs/provenance/t\"ä/attempt-000.json"
	escaped := "outputs/provenance/t%22%C3%A4/attempt-000.json"
	key := "v1/workflow-runs/" + runID + "/" + rel
	want := `attachment; filename="` + runID + `_t\"__provenance_attempt-000.json"; filename*=UTF-8''` +
		runID + `_t%22%C3%A4_provenance_attempt-000.json`
	for _, accept := range []string{"", "application/json"} {
		f := newFixture(t, "conquest")
		f.objects.keys[key] = true
		rec := f.getAccept(files+escaped, "alice", accept)
		if rec.Code != http.StatusFound && rec.Code != http.StatusOK {
			t.Fatalf("Accept %q: %d %s", accept, rec.Code, rec.Body)
		}
		if got := f.objects.params[0].Get("response-content-disposition"); got != want {
			t.Errorf("Accept %q: content disposition %q, want %q", accept, got, want)
		}
	}
	f := inlineFixture(t, "", 0)
	f.objects.keys[key] = true
	f.objects.content[key] = []byte("{}")
	rec := f.getInline(files+escaped+"?inline=1", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("inline: %d %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Disposition"); got != want {
		t.Errorf("inline: Content-Disposition %q, want %q", got, want)
	}
}
