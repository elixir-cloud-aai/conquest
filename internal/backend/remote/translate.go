package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/anuragxxd/conquest/internal/taskscope"
)

// TaskIDTag is set on every forwarded task, so operators of the remote
// endpoint can trace it back to Conquest.
const TaskIDTag = "conquest_task_id"

// serverFields are set by TES servers; a client must not send them.
var serverFields = []string{"id", "state", "logs", "creation_time"}

// Storage gives remote endpoints access to Conquest's objects without
// credentials: capability URLs of the storage gateway, and listings to
// expand directory inputs, which HTTP can't list.
type Storage interface {
	// EntryURL returns the URL of key for one input or output of a task,
	// carrying a capability that allows grant only.
	EntryURL(taskID, bucket, key string, grant Grant) string
	ListPrefix(ctx context.Context, bucket, prefix string) ([]string, error)
}

// Scope is what an entry's capability covers.
type Scope int

const (
	// ScopeObject is one object (FILE entries).
	ScopeObject Scope = iota
	// ScopePrefix is the keys below a prefix (DIRECTORY and wildcard
	// entries).
	ScopePrefix
	// ScopeNamePrefix is the keys in one directory whose names start with
	// a prefix (Key "<directory>/<name prefix>").
	ScopeNamePrefix
	// ScopeTree is one object and the keys below it as a directory (Key
	// "<key>": "<key>" and "<key>/..."), for exact wildcard outputs, which
	// may be a file or a directory (internal/outputglob).
	ScopeTree
)

// Grant is what an entry's capability allows: PUT (Write) or GET and HEAD,
// of Key (default: the entry URL's key) within Scope.
type Grant struct {
	Write bool
	Scope Scope
	Key   string
	// Attempt is the task's submission attempt the capability is minted
	// for (domain.Task.CapAttempt); 0: none recorded.
	Attempt int64
}

// TaskLister is a Storage that lists with the credentials of the task's run
// (internal/runbucket); directory inputs are expanded with it if Storage
// provides it.
type TaskLister interface {
	ListTaskPrefix(ctx context.Context, taskID, bucket, prefix string) ([]string, error)
}

// translate turns a stored Conquest task request into the body sent to an
// endpoint. Fields Conquest doesn't model are kept as they are.
//
//   - Server-set fields are dropped.
//   - Conquest's own tags (conquest_*, conquest.*) are dropped; the run's
//     tags the endpoint forwards (ForwardRunTags, not over the task's own),
//     the endpoint's configured tags and the Conquest task ID are added.
//   - Outputs are adapted to what TES servers support (rewriteOutputs).
//   - With the gateway style, DIRECTORY inputs become one FILE input per
//     object.
//   - s3:// URLs of inputs and outputs are written in the endpoint's style;
//     with the gateway style, each gets a capability for its own entry.
//
// attempt is the task's current submission attempt; gateway capabilities are
// minted for it.
func translate(ctx context.Context, payload json.RawMessage, cfg *EndpointConfig, taskID string, attempt int64, st Storage, log *slog.Logger) ([]byte, error) {
	var task map[string]any
	if err := json.Unmarshal(payload, &task); err != nil {
		return nil, fmt.Errorf("decode stored task: %w", err)
	}
	if task == nil {
		return nil, fmt.Errorf("stored task is empty")
	}
	for _, f := range serverFields {
		delete(task, f)
	}

	tags := map[string]any{}
	if old, ok := task["tags"].(map[string]any); ok {
		for k, v := range old {
			if !isConquestTag(k) {
				tags[k] = v
			}
		}
	}
	for k, v := range cfg.forwardedRunTags(ctx) {
		if _, set := tags[k]; !set {
			tags[k] = v
		}
	}
	for k, v := range cfg.Tags {
		tags[k] = v
	}
	tags[TaskIDTag] = taskID
	task["tags"] = tags

	grants := rewriteOutputs(task, cfg)
	if cfg.S3URLStyle == S3StyleGateway {
		if st == nil {
			return nil, fmt.Errorf("s3_url_style %q needs the storage gateway", S3StyleGateway)
		}
		if err := expandDirectoryInputs(ctx, task, taskID, st, log); err != nil {
			return nil, err
		}
	}

	for _, field := range []string{"inputs", "outputs"} {
		items, _ := task[field].([]any)
		for i, item := range items {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			raw, ok := obj["url"].(string)
			if !ok || raw == "" {
				continue
			}
			grant, ok := grants[i]
			if field != "outputs" || !ok {
				grant = entryGrant(obj, field == "outputs")
			}
			grant.Attempt = attempt
			rewritten, err := s3URLFor(raw, cfg, taskID, st, grant)
			if err != nil {
				return nil, fmt.Errorf("%s url %q: %w", field, raw, err)
			}
			obj["url"] = rewritten
		}
	}
	if cfg.TESVersion == TES10 {
		if found := Incompatibilities(payload, TES10); len(found) > 0 {
			return nil, fmt.Errorf("TES 1.0 can't express: %s", strings.Join(found, ", "))
		}
		downgradeTo10(task)
	}
	return json.Marshal(task)
}

// listPrefix lists with the task's run's credentials where st can.
func listPrefix(ctx context.Context, st Storage, taskID, bucket, prefix string) ([]string, error) {
	if tl, ok := st.(TaskLister); ok {
		return tl.ListTaskPrefix(ctx, taskID, bucket, prefix)
	}
	return st.ListPrefix(ctx, bucket, prefix)
}

// expandDirectoryInputs replaces each s3:// DIRECTORY input by FILE inputs
// for the objects below its URL, at the same relative paths. It leaves out
// keys with "." or ".." segments, as the gateway's listing does: their paths
// would leave the input's directory, and the gateway doesn't serve them.
func expandDirectoryInputs(ctx context.Context, task map[string]any, taskID string, st Storage, log *slog.Logger) error {
	items, _ := task["inputs"].([]any)
	var out []any
	for _, item := range items {
		obj, ok := item.(map[string]any)
		raw, _ := obj["url"].(string)
		if !ok || obj["type"] != "DIRECTORY" || !strings.HasPrefix(raw, "s3://") {
			out = append(out, item)
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return fmt.Errorf("input url %q: not an s3://<bucket>/<key> URL", raw)
		}
		prefix := strings.TrimPrefix(u.Path, "/")
		if prefix != "" && !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		keys, err := listPrefix(ctx, st, taskID, u.Host, prefix)
		if err != nil {
			return fmt.Errorf("list directory input %q: %w", raw, err)
		}
		base, _ := obj["path"].(string)
		for _, key := range keys {
			rel := strings.TrimPrefix(key, prefix)
			if rel == "" || strings.HasSuffix(rel, "/") {
				continue
			}
			if taskscope.HasDotSegment(key) {
				log.Warn("directory input: skipping key with dot segments", "task_id", taskID, "bucket", u.Host, "key", key)
				continue
			}
			file := map[string]any{
				"url":  "s3://" + u.Host + "/" + key,
				"path": strings.TrimRight(base, "/") + "/" + rel,
				"type": "FILE",
			}
			if name, ok := obj["name"]; ok {
				file["name"] = name
			}
			out = append(out, file)
		}
	}
	task["inputs"] = out
	return nil
}

func s3URLFor(raw string, cfg *EndpointConfig, taskID string, st Storage, grant Grant) (string, error) {
	if cfg.S3URLStyle != S3StyleGateway || !strings.HasPrefix(raw, "s3://") {
		return s3URL(raw, cfg.S3URLStyle, cfg.S3Host)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("not an s3://<bucket>/<key> URL")
	}
	return st.EntryURL(taskID, u.Host, strings.TrimPrefix(u.Path, "/"), grant), nil
}

// entryGrant is the grant of an input or output for its own URL: its
// object, or the keys below it for DIRECTORY entries and wildcard outputs.
func entryGrant(entry map[string]any, output bool) Grant {
	g := Grant{Write: output, Scope: ScopeObject}
	t, _ := entry["type"].(string)
	if t == "DIRECTORY" || (output && isWildcard(entry)) {
		g.Scope = ScopePrefix
	}
	return g
}

func isConquestTag(key string) bool {
	return strings.HasPrefix(key, "conquest_") || strings.HasPrefix(key, "conquest.")
}

// s3URL writes an s3://<bucket>/<key> URL in the given style. Other URLs
// are returned unchanged.
func s3URL(raw, style, s3Host string) (string, error) {
	if !strings.HasPrefix(raw, "s3://") || style != S3StyleEndpoint {
		return raw, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("not an s3://<bucket>/<key> URL")
	}
	return "s3://" + s3Host + "/" + u.Host + u.EscapedPath(), nil
}
