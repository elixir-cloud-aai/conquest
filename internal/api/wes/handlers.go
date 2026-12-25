package wes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/anuragxxd/conquest/internal/adapter"
	"github.com/anuragxxd/conquest/internal/controller"
	"github.com/anuragxxd/conquest/internal/domain"
	nfengine "github.com/anuragxxd/conquest/internal/engine/nextflow"
	smkengine "github.com/anuragxxd/conquest/internal/engine/snakemake"
	wdlengine "github.com/anuragxxd/conquest/internal/engine/wdl"
	"github.com/anuragxxd/conquest/internal/repository/pg"
	"github.com/anuragxxd/conquest/internal/storage"
)

// Handler holds the WES HTTP handlers.
type Handler struct {
	ctrl *controller.RunController
	// base holds the GA4GH service-info base fields; zero: none.
	base ServiceInfoBase
	// submitTimeout bounds a run submission from the handler's start; zero:
	// only the request's context.
	submitTimeout time.Duration
	// files serves runs' logs and outputs and names them by URL; nil: none,
	// and responses carry s3:// URIs.
	files Files
	// taskInfo describes tasks in task logs; nil: Conquest's own records only.
	taskInfo TaskInfo
	// executorLogs names tasks' stored stdout and stderr; nil: none.
	executorLogs ExecutorLogs
}

// Files serves runs' logs and outputs (GET FilesRoute) and names them by
// URL; runfiles.Server satisfies it.
type Files interface {
	http.Handler
	// URL returns the URL that serves uri, an object URI of run in layout,
	// or uri itself if it serves none.
	URL(run *domain.Run, layout storage.Layout, uri string) string
}

// TaskInfo describes tasks beyond Conquest's own records, e.g. where a
// remote endpoint runs them; provenance.Attacher satisfies it.
type TaskInfo interface {
	// DescribeTask returns the task's remote tes_uri ("" if none: the
	// handler then names Conquest's own TES path for a submitted local
	// task, nothing for others), its system log lines and the keys of its
	// provenance and usage records relative to the run's root ("": none).
	DescribeTask(t *domain.Task) (tesURI string, systemLogs []string, provenanceKey, usageKey string)
}

// RecordDigests is implemented by task info that knows the SHA-256 (hex)
// of a task's stored provenance and usage records ("" if not known).
type RecordDigests interface {
	RecordDigests(t *domain.Task) (provenanceDigest, usageDigest string)
}

// ExecutorLogs names the stored output of tasks' executors;
// tasklogs.Store satisfies it.
type ExecutorLogs interface {
	// TaskLogs returns the keys, relative to the run's root, of the
	// task's stored stdout and stderr ("": none), and system log lines
	// about them.
	TaskLogs(t *domain.Task) (stdout, stderr string, systemLogs []string)
}

// SetExecutorLogs makes task logs name tasks' stored output with el.
func (h *Handler) SetExecutorLogs(el ExecutorLogs) {
	h.executorLogs = el
}

// SetTaskInfo makes task logs describe tasks with ti.
func (h *Handler) SetTaskInfo(ti TaskInfo) {
	h.taskInfo = ti
}

// FilesRoute is the route of Files; it must equal runfiles.RoutePattern
// (tested there).
const FilesRoute = "/ga4gh/wes/v1/runs/{run_id}/files/*"

// SetFiles serves runs' logs and outputs with f, and names them by its URLs
// in responses. Call it before Routes.
func (h *Handler) SetFiles(f Files) {
	h.files = f
}

// SetSubmitTimeout bounds each run submission, body included, to d from the
// handler's start. Keep it below the server's write timeout: a submission
// that outlasts that stores a run whose ID the client never gets. Run
// buckets that take time to make (obc) stop waiting in time for the rest.
func (h *Handler) SetSubmitTimeout(d time.Duration) {
	h.submitTimeout = d
}

// SetServiceInfo makes service-info answer with the GA4GH base fields b,
// with type org.ga4gh:wes:1.1.0; an empty b.ID leaves them out.
func (h *Handler) SetServiceInfo(b ServiceInfoBase) {
	if b.ID == "" {
		h.base = ServiceInfoBase{}
		return
	}
	b.Type = &ServiceType{Group: "org.ga4gh", Artifact: "wes", Version: "1.1.0"}
	h.base = b
}

// NewHandler creates WES handlers.
func NewHandler(ctrl *controller.RunController) *Handler {
	return &Handler{ctrl: ctrl}
}

// Routes registers WES routes on the given chi router.
func (h *Handler) Routes(r chi.Router) {
	r.Get("/ga4gh/wes/v1/service-info", h.GetServiceInfo)
	r.Post("/ga4gh/wes/v1/runs", h.SubmitRun)
	r.Get("/ga4gh/wes/v1/runs", h.ListRuns)
	r.Get("/ga4gh/wes/v1/runs/{run_id}", h.GetRun)
	r.Get("/ga4gh/wes/v1/runs/{run_id}/status", h.GetRunStatus)
	r.Post("/ga4gh/wes/v1/runs/{run_id}/cancel", h.CancelRun)
	r.Get("/ga4gh/wes/v1/runs/{run_id}/tasks", h.ListRunTasks)
	r.Get("/ga4gh/wes/v1/runs/{run_id}/tasks/{task_id}", h.GetRunTask)
	if h.files != nil {
		r.Get(FilesRoute, h.files.ServeHTTP)
	}
}

func (h *Handler) GetServiceInfo(w http.ResponseWriter, r *http.Request) {
	counts, err := h.ctrl.ServiceStateCounts(r.Context())
	if err != nil {
		counts = make(controller.StateCounts)
	}

	stateCounts := make(map[string]int, len(counts))
	for s, n := range counts {
		stateCounts[string(s)] = n
	}

	workflowTypes := map[string]TypeVersions{}
	engineVersions := map[string]string{}
	tags := map[string]string{}
	for _, engine := range h.ctrl.SupportedEngines() {
		switch engine {
		case "nextflow":
			workflowTypes["NFL"] = TypeVersions{WorkflowTypeVersion: []string{"DSL2"}}
			engineVersions[engine] = nfengine.DefaultVersion()
			tags["nextflow_supported_versions"] = strings.Join(nfengine.SupportedVersions(), ",")
		case "snakemake":
			workflowTypes["SMK"] = TypeVersions{WorkflowTypeVersion: smkengine.SupportedVersions()}
			engineVersions[engine] = smkengine.DefaultVersion()
			tags["snakemake_supported_versions"] = strings.Join(smkengine.SupportedVersions(), ",")
		case "wdl":
			workflowTypes["WDL"] = TypeVersions{WorkflowTypeVersion: wdlengine.SupportedWDLVersions()}
			engineVersions[engine] = wdlengine.DefaultVersion()
			tags["wdl_supported_versions"] = strings.Join(wdlengine.SupportedVersions(), ",")
		}
	}

	info := ServiceInfo{ServiceInfoBase: h.base}
	info.WorkflowTypeVersions = workflowTypes
	info.SupportedWESVersions = []string{"1.1.0"}
	info.SupportedFilesystemProtocols = []string{"s3", "https"}
	info.WorkflowEngineVersions = engineVersions
	info.SystemStateCounts = stateCounts
	info.Tags = tags
	writeJSON(w, http.StatusOK, info)
}

func (h *Handler) SubmitRun(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.submitTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, h.submitTimeout)
		defer cancel()
	}
	req, err := parseRunRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Map WES request to controller request.
	ctrlReq := &controller.RunRequest{
		WorkflowType:             req.WorkflowType,
		WorkflowTypeVersion:      req.WorkflowTypeVersion,
		WorkflowURL:              req.WorkflowURL,
		WorkflowParams:           req.WorkflowParams,
		WorkflowEngine:           req.WorkflowEngine,
		WorkflowEngineVersion:    req.WorkflowEngineVersion,
		WorkflowEngineParameters: req.WorkflowEngineParameters,
		Tags:                     req.Tags,
	}

	run, err := h.ctrl.SubmitRun(ctx, ctrlReq)
	if err != nil {
		var ve *adapter.ValidationError
		if errors.As(err, &ve) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, RunID{RunID: run.RunID})
}

func (h *Handler) GetRun(w http.ResponseWriter, r *http.Request) {
	runID := chi.URLParam(r, "run_id")
	result, err := h.ctrl.GetRun(r.Context(), runID)
	if err != nil {
		handleGetError(w, err)
		return
	}

	run := result.Run
	var req RunRequest
	_ = json.Unmarshal(run.RequestPayload, &req)

	layout := h.ctrl.LayoutOf(run)
	resp := RunLog{
		RunID:       run.RunID,
		Request:     &req,
		State:       run.State,
		TaskLogsURL: result.TaskLogsURL,
		Outputs:     h.outputURLs(run, layout, result.Outputs),
		RunLog: &Log{
			StartTime: controller.TimeStr(run.StartedAt),
			EndTime:   controller.TimeStr(run.FinishedAt),
			Stdout:    h.fileURL(run, layout, layout.RunLogURI(run.RunID)),
		},
	}
	if run.DataDeletedAt != nil {
		resp.RunLog.Stdout = ""
		resp.RunLog.SystemLogs = dataDeletedLogs(*run.DataDeletedAt)
	}

	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) GetRunStatus(w http.ResponseWriter, r *http.Request) {
	runID := chi.URLParam(r, "run_id")
	state, err := h.ctrl.GetRunStatus(r.Context(), runID)
	if err != nil {
		handleGetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RunStatus{RunID: runID, State: state})
}

func (h *Handler) ListRuns(w http.ResponseWriter, r *http.Request) {
	pageSize := queryInt(r, "page_size", 50)
	pageToken := r.URL.Query().Get("page_token")

	result, err := h.ctrl.ListRuns(r.Context(), pageSize, pageToken)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	summaries := make([]RunSummary, 0, len(result.Runs))
	for _, run := range result.Runs {
		var tags map[string]string
		var req RunRequest
		if json.Unmarshal(run.RequestPayload, &req) == nil {
			tags = req.Tags
		}
		summaries = append(summaries, RunSummary{
			RunID:     run.RunID,
			State:     run.State,
			StartTime: run.StartedAt,
			EndTime:   run.FinishedAt,
			Tags:      tags,
		})
	}

	writeJSON(w, http.StatusOK, RunListResponse{
		Runs:          summaries,
		NextPageToken: result.NextToken,
	})
}

func (h *Handler) CancelRun(w http.ResponseWriter, r *http.Request) {
	runID := chi.URLParam(r, "run_id")
	err := h.ctrl.CancelRun(r.Context(), runID)
	if err != nil {
		var te *domain.TransitionError
		if errors.As(err, &te) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		handleGetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RunID{RunID: runID})
}

func (h *Handler) ListRunTasks(w http.ResponseWriter, r *http.Request) {
	runID := chi.URLParam(r, "run_id")
	pageSize := queryInt(r, "page_size", 50)
	pageToken := r.URL.Query().Get("page_token")

	result, err := h.ctrl.ListRunTasks(r.Context(), runID, pageSize, pageToken)
	if err != nil {
		handleGetError(w, err)
		return
	}

	run, layout, err := h.runLogs(r.Context(), runID)
	if err != nil {
		handleGetError(w, err)
		return
	}
	logs := make([]TaskLog, 0, len(result.Tasks))
	for _, t := range result.Tasks {
		logs = append(logs, h.taskLog(t, run, layout))
	}

	writeJSON(w, http.StatusOK, TaskListResponse{
		TaskLogs:      logs,
		NextPageToken: result.NextToken,
	})
}

func (h *Handler) GetRunTask(w http.ResponseWriter, r *http.Request) {
	runID := chi.URLParam(r, "run_id")
	taskID := chi.URLParam(r, "task_id")

	task, err := h.ctrl.GetRunTask(r.Context(), runID, taskID)
	if err != nil {
		handleGetError(w, err)
		return
	}

	run, layout, err := h.runLogs(r.Context(), runID)
	if err != nil {
		handleGetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h.taskLog(task, run, layout))
}

// taskLog returns the WES log of a task of run (nil: unknown) with the
// given layout.
func (h *Handler) taskLog(t *domain.Task, run *domain.Run, layout storage.Layout) TaskLog {
	l := TaskLog{
		ID:        t.TaskID,
		Name:      t.EngineTaskName,
		StartTime: controller.TimeStr(t.StartedAt),
		EndTime:   controller.TimeStr(t.FinishedAt),
		ExitCode:  t.ExitCode,
		TesURI:    fmt.Sprintf("/ga4gh/tes/v1/tasks/%s", t.TESTaskID),
	}
	deleted := run != nil && run.DataDeletedAt != nil
	if h.taskInfo != nil {
		uri, logs, provenanceKey, usageKey := h.taskInfo.DescribeTask(t)
		if uri != "" || t.BackendName != "" || t.BackendRef == "" {
			// Conquest's own TES path only for a local task that was
			// submitted: not where a remote task ran, nor any place for a
			// task that no backend took
			l.TesURI = uri
		}
		l.SystemLogs = logs
		// the records only through run files, which check the run's owner
		if run != nil && !deleted && h.files != nil {
			// each record's SHA-256 as Conquest stored it, where known:
			// the run's own code can write its bucket, not Conquest's
			// database
			var provenanceDigest, usageDigest string
			if d, ok := h.taskInfo.(RecordDigests); ok {
				provenanceDigest, usageDigest = d.RecordDigests(t)
			}
			if provenanceKey != "" {
				l.SystemLogs = append(l.SystemLogs, "provenance: "+h.fileURL(run, layout, layout.RunRootURI(t.RunID)+provenanceKey))
				if provenanceDigest != "" {
					l.SystemLogs = append(l.SystemLogs, "provenance sha256: "+provenanceDigest)
				}
			}
			if usageKey != "" {
				l.SystemLogs = append(l.SystemLogs, "usage: "+h.fileURL(run, layout, layout.RunRootURI(t.RunID)+usageKey))
				if usageDigest != "" {
					l.SystemLogs = append(l.SystemLogs, "usage sha256: "+usageDigest)
				}
			}
		}
	}
	// stdout and stderr only where they were stored: never a URL to a
	// missing object
	if h.executorLogs != nil {
		stdout, stderr, logs := h.executorLogs.TaskLogs(t)
		if stdout != "" {
			l.Stdout = h.fileURL(run, layout, layout.RunRootURI(t.RunID)+stdout)
		}
		if stderr != "" {
			l.Stderr = h.fileURL(run, layout, layout.RunRootURI(t.RunID)+stderr)
		}
		l.SystemLogs = append(l.SystemLogs, logs...)
	}
	if deleted {
		l.Stdout, l.Stderr = "", ""
		l.SystemLogs = append(l.SystemLogs, dataDeletedLogs(*run.DataDeletedAt)...)
	}
	return l
}

// fileURL returns the URL that serves uri, an object URI of run in layout,
// with Files; uri itself without Files or run.
func (h *Handler) fileURL(run *domain.Run, layout storage.Layout, uri string) string {
	if h.files == nil || run == nil {
		return uri
	}
	return h.files.URL(run, layout, uri)
}

// outputURLs returns the workflow outputs with every string value that is
// an object URI of run replaced by its fileURL; outputs as they are without
// Files, if they aren't JSON or if no value changed. Numbers keep their
// digits.
func (h *Handler) outputURLs(run *domain.Run, layout storage.Layout, outputs json.RawMessage) json.RawMessage {
	if h.files == nil || len(outputs) == 0 {
		return outputs
	}
	dec := json.NewDecoder(bytes.NewReader(outputs))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return outputs
	}
	changed := false
	v = mapStrings(v, func(s string) string {
		u := h.fileURL(run, layout, s)
		changed = changed || u != s
		return u
	})
	if !changed {
		return outputs
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return outputs
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// mapStrings returns v, a decoded JSON value, with f applied to every
// string in it.
func mapStrings(v any, f func(string) string) any {
	switch t := v.(type) {
	case string:
		return f(t)
	case []any:
		for i := range t {
			t[i] = mapStrings(t[i], f)
		}
		return t
	case map[string]any:
		for k := range t {
			t[k] = mapStrings(t[k], f)
		}
		return t
	default:
		return v
	}
}

// dataDeletedLogs are the system logs of a run, or a task of a run, whose
// data was deleted at deleted after the retention period: its log URIs
// would name deleted objects.
func dataDeletedLogs(deleted time.Time) []string {
	return []string{fmt.Sprintf("run data deleted at %s: the retention period of finished runs passed; logs and outputs are gone",
		deleted.UTC().Format(time.RFC3339))}
}

// ---------------------------------------------------------------------------
// Multipart parsing
// ---------------------------------------------------------------------------

func parseRunRequest(r *http.Request) (*RunRequest, error) {
	contentType := r.Header.Get("Content-Type")

	if isJSON(contentType) {
		var req RunRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		return &req, nil
	}

	if err := r.ParseMultipartForm(32 << 20); err != nil {
		return nil, err
	}

	req := &RunRequest{
		WorkflowType:          r.FormValue("workflow_type"),
		WorkflowTypeVersion:   r.FormValue("workflow_type_version"),
		WorkflowURL:           r.FormValue("workflow_url"),
		WorkflowEngine:        r.FormValue("workflow_engine"),
		WorkflowEngineVersion: r.FormValue("workflow_engine_version"),
	}

	if v := r.FormValue("workflow_params"); v != "" {
		req.WorkflowParams = json.RawMessage(v)
	}
	if v := r.FormValue("workflow_engine_parameters"); v != "" {
		req.WorkflowEngineParameters = json.RawMessage(v)
	}
	if v := r.FormValue("tags"); v != "" {
		var tags map[string]string
		if err := json.Unmarshal([]byte(v), &tags); err == nil {
			req.Tags = tags
		}
	}

	return req, nil
}

func isJSON(contentType string) bool {
	return len(contentType) >= 16 && contentType[:16] == "application/json"
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// runLogs returns the run and the layout of its objects, in the run's
// bucket; nil and the server's layout if there is no such run. Any other
// error is returned: the run's data may be gone (run.DataDeletedAt), so
// its log URIs can't be given.
func (h *Handler) runLogs(ctx context.Context, runID string) (*domain.Run, storage.Layout, error) {
	run, err := h.ctrl.Run(ctx, runID)
	if errors.Is(err, pg.ErrNotFound) || (err == nil && run == nil) {
		return nil, h.ctrl.Layout(), nil
	}
	if err != nil {
		return nil, storage.Layout{}, err
	}
	return run, h.ctrl.LayoutOf(run), nil
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, ErrorResponse{Msg: msg, StatusCode: status})
}

func handleGetError(w http.ResponseWriter, err error) {
	if errors.Is(err, pg.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}

func queryInt(r *http.Request, key string, fallback int) int {
	v := r.URL.Query().Get(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}
