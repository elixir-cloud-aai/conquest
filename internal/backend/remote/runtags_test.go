package remote

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// submitTags submits the stored test task with the given run tags in the
// context and returns the tags the endpoint received.
func submitTags(t *testing.T, runTags map[string]string, mutate func(*EndpointConfig)) map[string]any {
	t.Helper()
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, mutate)
	ctx := context.Background()
	if runTags != nil {
		ctx = WithRunTags(ctx, runTags)
	}
	if err := b.Submit(ctx, newTask()); err != nil {
		t.Fatalf("submit: %v", err)
	}
	tags, _ := fake.created[0]["tags"].(map[string]any)
	return tags
}

func forwarding(patterns ...string) func(*EndpointConfig) {
	return func(c *EndpointConfig) { c.ForwardRunTags = patterns }
}

// Run tags whose keys match a pattern are added to the task; others aren't.
func TestForwardRunTagsCopiesMatchingRunTags(t *testing.T) {
	got := submitTags(t, map[string]string{
		"gateway.pipeline": "locality",
		"gateway.note":     "x",
		"project":          "p1",
		"projects":         "no",
		"other":            "no",
	}, forwarding("gateway.*", "project"))

	want := map[string]any{"user": "kept", "gateway.pipeline": "locality", "gateway.note": "x", "project": "p1", TaskIDTag: "t1"}
	if mustJSON(got) != mustJSON(want) {
		t.Errorf("tags = %s, want %s", mustJSON(got), mustJSON(want))
	}
}

// Without forward_run_tags, run tags are not forwarded: tasks look as
// before.
func TestForwardRunTagsIsOffByDefault(t *testing.T) {
	got := submitTags(t, map[string]string{"gateway.pipeline": "locality", "user": "run"}, nil)

	want := map[string]any{"user": "kept", TaskIDTag: "t1"}
	if mustJSON(got) != mustJSON(want) {
		t.Errorf("tags = %s, want %s", mustJSON(got), mustJSON(want))
	}
}

// A task without run tags in its context gets none.
func TestForwardRunTagsWithoutRunTags(t *testing.T) {
	got := submitTags(t, nil, forwarding("*"))

	want := map[string]any{"user": "kept", TaskIDTag: "t1"}
	if mustJSON(got) != mustJSON(want) {
		t.Errorf("tags = %s, want %s", mustJSON(got), mustJSON(want))
	}
}

// Run tags never overwrite tags Conquest sets itself (the endpoint's tags,
// conquest_task_id), nor the engine's tags of the task. "*" matches every
// key here, as none contains "/".
func TestForwardRunTagsNeverOverwriteOtherTags(t *testing.T) {
	got := submitTags(t, map[string]string{
		"gateway.backends": "forged",
		TaskIDTag:          "forged",
		"user":             "run",
		"gateway.pipeline": "locality",
	}, func(c *EndpointConfig) {
		c.ForwardRunTags = []string{"*"}
		c.Tags = map[string]string{"gateway.backends": "tesk"}
	})

	want := map[string]any{"user": "kept", "gateway.backends": "tesk", "gateway.pipeline": "locality", TaskIDTag: "t1"}
	if mustJSON(got) != mustJSON(want) {
		t.Errorf("tags = %s, want %s", mustJSON(got), mustJSON(want))
	}
}

// Conquest's own run tags (conquest_*, conquest.*) are never forwarded,
// even by patterns that match them.
func TestForwardRunTagsNeverForwardsConquestTags(t *testing.T) {
	got := submitTags(t, map[string]string{
		"conquest.data_class":  "public",
		"conquest.tes_backend": "tes-a",
		"conquest_run_id":      "r1",
		"gateway.pipeline":     "locality",
	}, forwarding("*", "conquest*", "conquest.data_class"))

	want := map[string]any{"user": "kept", "gateway.pipeline": "locality", TaskIDTag: "t1"}
	if mustJSON(got) != mustJSON(want) {
		t.Errorf("tags = %s, want %s", mustJSON(got), mustJSON(want))
	}
}

// Patterns are path.Match globs: "*" and "?" never match "/", so keys
// with "/" need a pattern that spells the "/" out.
func TestForwardRunTagsWildcardsDontMatchSlash(t *testing.T) {
	runTags := map[string]string{"example.org/route": "x", "gateway.pipeline": "locality"}

	got := submitTags(t, runTags, forwarding("*", "example.org?route"))
	want := map[string]any{"user": "kept", "gateway.pipeline": "locality", TaskIDTag: "t1"}
	if mustJSON(got) != mustJSON(want) {
		t.Errorf("tags = %s, want %s", mustJSON(got), mustJSON(want))
	}

	got = submitTags(t, runTags, forwarding("example.org/*"))
	want = map[string]any{"user": "kept", "example.org/route": "x", TaskIDTag: "t1"}
	if mustJSON(got) != mustJSON(want) {
		t.Errorf("tags = %s, want %s", mustJSON(got), mustJSON(want))
	}
}

// A task stored without tags still gets the run's matching tags.
func TestForwardRunTagsToTaskWithoutTags(t *testing.T) {
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, forwarding("gateway.pipeline"))
	task := newTask()
	task.TaskRequestPayload = json.RawMessage(`{"executors": [{"image": "busybox", "command": ["true"]}]}`)

	if err := b.Submit(WithRunTags(context.Background(), map[string]string{"gateway.pipeline": "locality"}), task); err != nil {
		t.Fatalf("submit: %v", err)
	}

	want := map[string]any{"gateway.pipeline": "locality", TaskIDTag: "t1"}
	if got := fake.created[0]["tags"]; mustJSON(got) != mustJSON(want) {
		t.Errorf("tags = %s, want %s", mustJSON(got), mustJSON(want))
	}
}

// Forwarded run tags go to endpoints that only speak TES 1.0 too.
func TestForwardRunTagsToTES10Endpoint(t *testing.T) {
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, func(c *EndpointConfig) {
		c.TESVersion = TES10
		c.ForwardRunTags = []string{"gateway.*"}
	})
	task := newTask()
	task.TaskRequestPayload = json.RawMessage(`{"executors": [{"image": "busybox", "command": ["true"]}]}`)

	if err := b.Submit(WithRunTags(context.Background(), map[string]string{"gateway.pipeline": "locality"}), task); err != nil {
		t.Fatalf("submit: %v", err)
	}

	want := map[string]any{"gateway.pipeline": "locality", TaskIDTag: "t1"}
	if got := fake.created[0]["tags"]; mustJSON(got) != mustJSON(want) {
		t.Errorf("tags = %s, want %s", mustJSON(got), mustJSON(want))
	}
}

// The setting is read from the config key forward_run_tags.
func TestForwardRunTagsConfigKey(t *testing.T) {
	var cfg EndpointConfig
	if err := json.Unmarshal([]byte(`{"name":"protes","url":"https://p/v1","forward_run_tags":["gateway.*"]}`), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(cfg.ForwardRunTags) != 1 || cfg.ForwardRunTags[0] != "gateway.*" {
		t.Errorf("ForwardRunTags = %q", cfg.ForwardRunTags)
	}
}

func TestValidateForwardRunTags(t *testing.T) {
	for name, tc := range map[string]struct {
		patterns []string
		wantErr  string
	}{
		"unset":         {},
		"globs":         {patterns: []string{"gateway.*", "project", "site-?", "[ab].x"}},
		"empty pattern": {patterns: []string{"gateway.*", ""}, wantErr: "empty"},
		"bad pattern":   {patterns: []string{"gateway.["}, wantErr: `"gateway.["`},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := EndpointConfig{Name: "protes", URL: "https://p/v1", ForwardRunTags: tc.patterns}
			err := cfg.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validate: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "forward_run_tags") || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validate = %v, want an error about forward_run_tags with %q", err, tc.wantErr)
			}
		})
	}
}

// RunTagsFromContext gives what WithRunTags set, and nil without it.
func TestRunTagsContext(t *testing.T) {
	if got := RunTagsFromContext(context.Background()); got != nil {
		t.Errorf("RunTagsFromContext(empty) = %v, want nil", got)
	}
	tags := map[string]string{"k": "v"}
	if got := RunTagsFromContext(WithRunTags(context.Background(), tags)); got["k"] != "v" || len(got) != 1 {
		t.Errorf("RunTagsFromContext = %v, want %v", got, tags)
	}
}
