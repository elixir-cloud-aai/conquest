package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

const testOwner = "https://idp/|user-1@example.org"

func withOnBehalfOf(c *EndpointConfig) {
	c.OnBehalfOfHeader = "X-On-Behalf-Of"
	c.OnBehalfOfIssuer = "https://idp/"
}

// With the setting on, POST /tasks names the run owner's subject, and no
// other request does.
func TestOnBehalfOfHeaderNamesTheRunOwnerOnCreateOnly(t *testing.T) {
	fake := &fakeTES{state: "RUNNING"}
	b, _ := newTestBackend(t, fake, withOnBehalfOf)
	ctx := WithRunOwner(context.Background(), testOwner)
	task := newTask()

	if err := b.Submit(ctx, task); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if _, err := b.Refresh(ctx, task); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if err := b.Cancel(ctx, task); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	if len(fake.headers) != 3 {
		t.Fatalf("requests = %d, want 3", len(fake.headers))
	}
	if got := fake.headers[0].Values("X-On-Behalf-Of"); len(got) != 1 || got[0] != "user-1@example.org" {
		t.Errorf("POST /tasks X-On-Behalf-Of = %q, want [user-1@example.org]", got)
	}
	for i, h := range fake.headers[1:] {
		if v := h.Get("X-On-Behalf-Of"); v != "" {
			t.Errorf("request %d after create sent X-On-Behalf-Of %q", i+2, v)
		}
	}
}

// The subject is everything after the first "|": subjects may contain "|"
// (e.g. "auth0|123"), issuer URLs can't.
func TestOnBehalfOfKeepsBarsInTheSubject(t *testing.T) {
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, withOnBehalfOf)

	if err := b.Submit(WithRunOwner(context.Background(), "https://idp/|auth0|123"), newTask()); err != nil {
		t.Fatalf("submit: %v", err)
	}

	if got := fake.headers[0].Get("X-On-Behalf-Of"); got != "auth0|123" {
		t.Errorf("X-On-Behalf-Of = %q, want auth0|123", got)
	}
}

// Runs without an owner (authentication off, or created before it) send
// no header.
func TestOnBehalfOfWithoutOwnerSendsNoHeader(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"no owner":    context.Background(),
		"empty owner": WithRunOwner(context.Background(), ""),
	} {
		fake := &fakeTES{}
		b, _ := newTestBackend(t, fake, withOnBehalfOf)

		if err := b.Submit(ctx, newTask()); err != nil {
			t.Errorf("%s: submit: %v", name, err)
			continue
		}

		if _, ok := fake.headers[0]["X-On-Behalf-Of"]; ok {
			t.Errorf("%s: X-On-Behalf-Of sent: %q", name, fake.headers[0].Get("X-On-Behalf-Of"))
		}
	}
}

// Off by default: the owner is never sent.
func TestOnBehalfOfIsOffByDefault(t *testing.T) {
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, nil)

	if err := b.Submit(WithRunOwner(context.Background(), testOwner), newTask()); err != nil {
		t.Fatalf("submit: %v", err)
	}

	for name, values := range fake.headers[0] {
		for _, v := range values {
			if strings.Contains(v, "user-1") {
				t.Errorf("header %s carries the owner: %q", name, v)
			}
		}
	}
	if body, _ := json.Marshal(fake.created[0]); strings.Contains(string(body), "user-1") || strings.Contains(string(body), "https://idp/") {
		t.Errorf("task body carries the owner: %s", body)
	}
}

// Subjects proTES refuses (empty, surrounding whitespace, not printable
// ASCII, over 1024 bytes), owners without an issuer and owners at another
// issuer than on_behalf_of_issuer are not sent; the
// task is submitted without the header, and a warning names the run but not
// the subject.
func TestOnBehalfOfSkipsSubjectsTheEndpointWouldRefuse(t *testing.T) {
	for name, owner := range map[string]string{
		"empty subject":       "https://idp/|",
		"leading space":       "https://idp/| alice",
		"trailing space":      "https://idp/|alice ",
		"non-ASCII":           "https://idp/|jürgen",
		"control character":   "https://idp/|ali\tce",
		"DEL":                 "https://idp/|alice\x7f",
		"only a space":        "https://idp/| ",
		"line break":          "https://idp/|alice\r\nX-Evil: 1",
		"too long":            "https://idp/|" + strings.Repeat("a", 1025),
		"no issuer separator": "alice",
		"other issuer":        "https://other-idp/|alice",
		"issuer prefix":       "https://idp/x|alice",
	} {
		fake := &fakeTES{}
		var logs bytes.Buffer
		b, _ := newTestBackend(t, fake, withOnBehalfOf)
		b.log = slog.New(slog.NewTextHandler(&logs, nil))

		if err := b.Submit(WithRunOwner(context.Background(), owner), newTask()); err != nil {
			t.Errorf("%s: submit: %v", name, err)
			continue
		}

		if _, ok := fake.headers[0]["X-On-Behalf-Of"]; ok {
			t.Errorf("%s: X-On-Behalf-Of sent: %q", name, fake.headers[0].Get("X-On-Behalf-Of"))
		}
		if !strings.Contains(logs.String(), "run_id=r1") {
			t.Errorf("%s: no warning naming the run: %s", name, logs.String())
		}
		subject := owner
		if _, after, found := strings.Cut(owner, "|"); found {
			subject = after
		}
		for _, leak := range []string{strings.TrimSpace(subject), "alice", "jürgen"} {
			if leak != "" && strings.Contains(logs.String(), leak) {
				t.Errorf("%s: warning discloses the subject: %s", name, logs.String())
			}
		}
	}
}

// Subjects at the edges of what proTES accepts are sent verbatim: 1024
// bytes, inner spaces, the last printable ASCII character.
func TestOnBehalfOfSendsSubjectsAtTheLimits(t *testing.T) {
	for name, sub := range map[string]string{
		"1024 bytes":  strings.Repeat("a", 1024),
		"inner space": "alice smith",
		"tilde":       "~alice",
	} {
		fake := &fakeTES{}
		b, _ := newTestBackend(t, fake, withOnBehalfOf)

		if err := b.Submit(WithRunOwner(context.Background(), "https://idp/|"+sub), newTask()); err != nil {
			t.Errorf("%s: submit: %v", name, err)
			continue
		}

		if got := fake.headers[0].Get("X-On-Behalf-Of"); got != sub {
			t.Errorf("%s: X-On-Behalf-Of = %q (%d bytes), want %q", name, got, len(got), sub)
		}
	}
}

// The setting is read from the config key on_behalf_of_header.
func TestOnBehalfOfHeaderConfigKey(t *testing.T) {
	var cfg EndpointConfig
	if err := json.Unmarshal([]byte(`{"name":"protes","url":"https://p/v1","on_behalf_of_header":"X-On-Behalf-Of","on_behalf_of_issuer":"https://idp/"}`), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.OnBehalfOfHeader != "X-On-Behalf-Of" || cfg.OnBehalfOfIssuer != "https://idp/" {
		t.Errorf("OnBehalfOfHeader = %q, OnBehalfOfIssuer = %q", cfg.OnBehalfOfHeader, cfg.OnBehalfOfIssuer)
	}
}

func TestValidateOnBehalfOfHeader(t *testing.T) {
	for name, tc := range map[string]struct {
		header  string
		headers map[string]string
		ok      bool
		issuer  string
	}{
		"header without issuer":  {"X-On-Behalf-Of", nil, false, "-"},
		"issuer without header":  {"", nil, false, "https://idp/"},
		"issuer with bar":        {"X-On-Behalf-Of", nil, false, "https://idp/|x"},
		"issuer with space":      {"X-On-Behalf-Of", nil, false, "https://idp/ "},
		"off":                    {"", nil, true, ""},
		"X-On-Behalf-Of":         {"X-On-Behalf-Of", nil, true, ""},
		"underscore":             {"X_On_Behalf_Of", nil, false, ""},
		"space":                  {"X On", nil, false, ""},
		"colon":                  {"X-On:", nil, false, ""},
		"non-ASCII":              {"X-Für", nil, false, ""},
		"authorization":          {"authorization", nil, false, ""},
		"via":                    {"Via", nil, false, ""},
		"accept":                 {"Accept", nil, false, ""},
		"content-type":           {"Content-Type", nil, false, ""},
		"also a static header":   {"X-On-Behalf-Of", map[string]string{"x-on-behalf-of": "alice"}, false, ""},
		"other static header ok": {"X-On-Behalf-Of", map[string]string{"X-Site": "eu"}, true, ""},
		"static Accept":          {"", map[string]string{"Accept": "text/plain"}, false, ""},
	} {
		issuer := tc.issuer
		switch {
		case issuer == "-":
			issuer = ""
		case issuer == "" && tc.header != "":
			issuer = "https://idp/"
		}
		cfg := EndpointConfig{Name: "a", URL: "https://x", OnBehalfOfHeader: tc.header, OnBehalfOfIssuer: issuer, Headers: tc.headers}
		err := cfg.Validate()
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok=%v", name, err, tc.ok)
		}
	}
}

// The header name is sent in canonical form, however it is configured.
func TestOnBehalfOfHeaderNameIsCaseInsensitive(t *testing.T) {
	fake := &fakeTES{}
	b, _ := newTestBackend(t, fake, func(c *EndpointConfig) {
		withOnBehalfOf(c)
		c.OnBehalfOfHeader = "x-on-behalf-of"
	})

	if err := b.Submit(WithRunOwner(context.Background(), testOwner), newTask()); err != nil {
		t.Fatalf("submit: %v", err)
	}

	if got := fake.headers[0].Get("X-On-Behalf-Of"); got != "user-1@example.org" {
		t.Errorf("X-On-Behalf-Of = %q", got)
	}
}
