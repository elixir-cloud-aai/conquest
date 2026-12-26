package storagegw

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/anuragxxd/conquest/internal/domain"
)

// age returns a pointer to d, as the task store reports the age of the
// task's current attempt.
func age(d time.Duration) *time.Duration { return &d }

// attemptTask is an active task whose current capability attempt is n,
// begun ago (nil: no attempt begun), assigned to a backend or not.
func attemptTask(n int64, ago *time.Duration, assigned bool) *domain.Task {
	task := activeTask()
	task.CapAttempt = n
	task.CapAttemptAge = ago
	if assigned {
		task.BackendName, task.BackendRef = "remote", "remote-task-1"
	}
	return task
}

// Entry capabilities of an attempt carry its number; those of the attempt
// that is current work, those of earlier attempts get 410.
func TestAttemptCapabilities(t *testing.T) {
	task := attemptTask(2, age(time.Second), false)
	gw, p, h := newGateway(t, task)
	refused := gw.EntryURL("t1", "conquest", "run/work/ab/.command.sh", Grant{Attempt: 1})
	current := gw.EntryURL("t1", "conquest", "run/work/ab/.command.sh", Grant{Attempt: 2})
	if refused == current {
		t.Fatal("capabilities of two attempts are the same")
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		if rec := do(t, h, method, refused); rec.Code != http.StatusGone {
			t.Errorf("refused attempt, %s: status = %d, want 410", method, rec.Code)
		}
		if rec := do(t, h, method, current); rec.Code != http.StatusTemporaryRedirect {
			t.Errorf("current attempt, %s: status = %d, want 307", method, rec.Code)
		}
	}
	out := gw.EntryURL("t1", "conquest", "run/work/ab/.exitcode", Grant{Write: true, Attempt: 1})
	if rec := do(t, h, http.MethodPut, out); rec.Code != http.StatusGone {
		t.Errorf("refused attempt, PUT: status = %d, want 410", rec.Code)
	}
	// the endpoint that accepted the attempt keeps working once its
	// assignment is recorded, however long ago the attempt began
	task.BackendName, task.BackendRef = "remote", "remote-task-1"
	task.CapAttemptAge = age(48 * time.Hour)
	if rec := do(t, h, http.MethodGet, current); rec.Code != http.StatusTemporaryRedirect {
		t.Errorf("accepted attempt: status = %d, want 307", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, refused); rec.Code != http.StatusGone {
		t.Errorf("refused attempt after the assignment: status = %d, want 410", rec.Code)
	}
	for _, c := range p.calls {
		if strings.Contains(c, "PUT") {
			t.Errorf("presigned a PUT for a refused attempt: %v", p.calls)
		}
	}
}

// Before the task's assignment is recorded, the current attempt works only
// within the submit window after it began, so that a refused attempt whose
// revocation couldn't be written ends on its own, while an endpoint that
// stages before the assignment is recorded keeps working.
func TestAttemptSubmitWindow(t *testing.T) {
	for name, tc := range map[string]struct {
		window   time.Duration
		ago      *time.Duration
		assigned bool
		want     int
	}{
		"default window, staging at once":        {0, age(time.Second), false, http.StatusTemporaryRedirect},
		"default window, just inside":            {0, age(DefaultSubmitWindow - time.Second), false, http.StatusTemporaryRedirect},
		"default window, at the end":             {0, age(DefaultSubmitWindow), false, http.StatusGone},
		"default window, after it":               {0, age(time.Hour), false, http.StatusGone},
		"configured window, inside":              {10 * time.Minute, age(9 * time.Minute), false, http.StatusTemporaryRedirect},
		"configured window, after it":            {10 * time.Minute, age(11 * time.Minute), false, http.StatusGone},
		"no begin time recorded":                 {0, nil, false, http.StatusGone},
		"assigned, long after the window":        {0, age(24 * time.Hour), true, http.StatusTemporaryRedirect},
		"assigned, no begin time (fails closed)": {0, nil, true, http.StatusTemporaryRedirect},
	} {
		t.Run(name, func(t *testing.T) {
			gw, _, h := newGatewayWith(t, attemptTask(3, tc.ago, tc.assigned), Config{Secret: secret, SubmitWindow: tc.window})
			u := gw.EntryURL("t1", "conquest", "run/work/ab/.command.sh", Grant{Attempt: 3})
			if rec := do(t, h, http.MethodGet, u); rec.Code != tc.want {
				t.Errorf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

// Capabilities of the earlier format (four parts, no attempt) and legacy
// path URLs work only for tasks that never had an attempt (dispatched before
// the upgrade); the task-wide capability of Conquest's own pods (grant "t")
// works whatever the attempt.
func TestAttemptUpgradeRules(t *testing.T) {
	legacy := func(gw *Gateway, key string) string {
		return "http://conquest.example.org:30794" + RoutePrefix + "/t1/" + gw.legacySign(gw.keys[0], "t1") + "/conquest/" + key
	}
	for _, tc := range []struct {
		name    string
		attempt int64
		want    int
	}{
		{"dispatched before the upgrade", 0, http.StatusTemporaryRedirect},
		{"dispatched after the upgrade", 1, http.StatusGone},
	} {
		task := attemptTask(tc.attempt, age(time.Second), true)
		gw, _, h := newGatewayWith(t, task, Config{Secret: secret, LegacyURLs: true})
		old := gw.EntryURL("t1", "conquest", "run/work/ab/.command.sh", Grant{})
		if n := strings.Count(old[strings.Index(old, "cap=")+4:], "."); n != 3 {
			t.Fatalf("attempt 0 minted a token with %d dots, want the four-part format", n)
		}
		if rec := do(t, h, http.MethodGet, old); rec.Code != tc.want {
			t.Errorf("%s: four-part entry token: status = %d, want %d", tc.name, rec.Code, tc.want)
		}
		if rec := do(t, h, http.MethodGet, legacy(gw, "run/work/ab/.command.sh")); rec.Code != tc.want {
			t.Errorf("%s: legacy path URL: status = %d, want %d", tc.name, rec.Code, tc.want)
		}
		if rec := do(t, h, http.MethodGet, taskURL(gw, "t1", "conquest", "run/work/ab/.command.sh")); rec.Code != http.StatusTemporaryRedirect {
			t.Errorf("%s: task-wide token of Conquest's pods: status = %d, want 307", tc.name, rec.Code)
		}
	}
}

// Attempt 0 is never accepted in the five-part format, and the attempt is
// covered by the MAC: a token moved to another attempt is refused as a
// forged one (404).
func TestAttemptTokenShapes(t *testing.T) {
	gw, p, h := newGateway(t, attemptTask(2, age(time.Second), false))
	good := gw.EntryURL("t1", "conquest", "run/work/ab/.command.sh", Grant{Attempt: 2})
	base, token, _ := strings.Cut(good, "?cap=")
	parts := strings.Split(token, ".")
	if len(parts) != 5 || parts[2] != "2" {
		t.Fatalf("token %q: want five parts with attempt 2", token)
	}
	for name, mutate := range map[string]func([]string){
		"attempt changed":      func(p []string) { p[2] = "3" },
		"attempt zero":         func(p []string) { p[2] = "0" },
		"attempt with sign":    func(p []string) { p[2] = "+2" },
		"attempt leading zero": func(p []string) { p[2] = "02" },
		"attempt not a number": func(p []string) { p[2] = "x" },
		"attempt negative":     func(p []string) { p[2] = "-2" },
		"attempt out of range": func(p []string) { p[2] = "99999999999999999999" },
	} {
		mutated := append([]string(nil), parts...)
		mutate(mutated)
		if rec := do(t, h, http.MethodGet, base+"?cap="+strings.Join(mutated, ".")); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", name, rec.Code)
		}
	}
	// a five-part token of grant t was never issued
	task := gw.TaskRoot(gw.cfg.PublicURL, "t1")
	_, tt, _ := strings.Cut(task, "?cap=")
	tp := strings.Split(tt, ".")
	forged := tp[0] + "." + tp[1] + ".2." + tp[2] + "." + tp[3]
	if rec := do(t, h, http.MethodGet, base+"?cap="+forged); rec.Code != http.StatusNotFound {
		t.Errorf("five-part task-wide token: status = %d, want 404", rec.Code)
	}
	if len(p.calls) != 0 {
		t.Errorf("presigned = %v", p.calls)
	}
}

func TestNewRefusesNegativeSubmitWindow(t *testing.T) {
	_, err := New(Config{PublicURL: "https://c.example.org", Secret: secret, Buckets: []string{"b"}, SubmitWindow: -time.Second}, tasks{}, runIn(domain.StateRunning), &presigner{}, nil)
	if err == nil {
		t.Fatal("negative submit window accepted")
	}
}

// A negative attempt is a programming error: EntryURL refuses to mint it.
func TestEntryURLPanicsOnANegativeAttempt(t *testing.T) {
	gw, _, _ := newGateway(t, attemptTask(1, age(time.Second), false))
	defer func() {
		if recover() == nil {
			t.Error("EntryURL minted a token for attempt -1")
		}
	}()
	gw.EntryURL("t1", "conquest", "run/x", Grant{Attempt: -1})
}
