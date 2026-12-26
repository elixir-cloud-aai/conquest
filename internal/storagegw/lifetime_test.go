package storagegw

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/anuragxxd/conquest/internal/domain"
)

// routes mounts gw on a new router.
func routes(gw *Gateway) http.Handler {
	r := chi.NewRouter()
	gw.Routes(r)
	return r
}

// lifetimeNow is the fixed clock of the lifetime tests.
var lifetimeNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// lifetimeGateway serves task, with cfg's lifetimes, at lifetimeNow; u is a
// task-wide URL of one of its outputs.
func lifetimeGateway(t *testing.T, task *domain.Task, cfg Config) (gw *Gateway, h http.Handler, u string) {
	t.Helper()
	cfg.Secret = secret
	gw, _, h = newGatewayWith(t, task, cfg)
	gw.now = func() time.Time { return lifetimeNow }
	return gw, h, taskURL(gw, "t1", "conquest", "run/work/ab/.exitcode")
}

func TestLifetimeDefaults(t *testing.T) {
	gw, _, _ := newGateway(t, activeTask())
	if gw.cfg.PresignExpiry != 15*time.Minute || gw.cfg.Grace != 10*time.Minute || gw.cfg.MaxLifetime != 7*24*time.Hour {
		t.Errorf("presign expiry %s, grace %s, maximum lifetime %s; want 15m, 10m, 168h",
			gw.cfg.PresignExpiry, gw.cfg.Grace, gw.cfg.MaxLifetime)
	}
}

// A task's capabilities stop working at the maximum lifetime after it was
// created, whatever its state: a task that never ends at its endpoint loses
// access too.
func TestMaxLifetime(t *testing.T) {
	for name, tc := range map[string]struct {
		max, age time.Duration
		want     int
	}{
		"default, young":           {0, time.Hour, http.StatusTemporaryRedirect},
		"default, just before end": {0, 7*24*time.Hour - time.Second, http.StatusTemporaryRedirect},
		"default, at the end":      {0, 7 * 24 * time.Hour, http.StatusGone},
		"default, older":           {0, 8 * 24 * time.Hour, http.StatusGone},
		"configured, before end":   {time.Hour, 59 * time.Minute, http.StatusTemporaryRedirect},
		"configured, at the end":   {time.Hour, time.Hour, http.StatusGone},
		"configured, older":        {time.Hour, 2 * time.Hour, http.StatusGone},
	} {
		t.Run(name, func(t *testing.T) {
			for _, state := range []domain.State{domain.StateQueued, domain.StateInitializing, domain.StateRunning, domain.StatePaused, domain.StateUnknown} {
				task := activeTask()
				task.State = state
				task.CreatedAt = lifetimeNow.Add(-tc.age)
				_, h, u := lifetimeGateway(t, task, Config{MaxLifetime: tc.max})
				if rec := do(t, h, http.MethodPut, u); rec.Code != tc.want {
					t.Errorf("%s: status = %d, want %d", state, rec.Code, tc.want)
				}
			}
		})
	}
}

// A task without a creation time is refused: the cap can't be checked.
func TestMaxLifetimeNeedsCreationTime(t *testing.T) {
	task := activeTask()
	task.CreatedAt = time.Time{}
	_, h, u := lifetimeGateway(t, task, Config{})
	if rec := do(t, h, http.MethodGet, u); rec.Code != http.StatusGone {
		t.Errorf("status = %d, want 410", rec.Code)
	}
}

// The grace period after a task's end doesn't extend its capabilities past
// the maximum lifetime.
func TestMaxLifetimeCapsGrace(t *testing.T) {
	task := activeTask()
	task.CreatedAt = lifetimeNow.Add(-time.Hour)
	task.State = domain.StateComplete
	finished := lifetimeNow.Add(-time.Minute)
	task.FinishedAt = &finished
	_, h, u := lifetimeGateway(t, task, Config{MaxLifetime: time.Hour})
	if rec := do(t, h, http.MethodPut, u); rec.Code != http.StatusGone {
		t.Errorf("status = %d, want 410", rec.Code)
	}
}

// Canceling a task revokes its capabilities at once, without a grace period.
func TestCancelRevokesAtOnce(t *testing.T) {
	for _, state := range []domain.State{domain.StateCanceling, domain.StateCanceled} {
		task := activeTask()
		task.CreatedAt = lifetimeNow.Add(-time.Hour)
		task.State = state
		if state.IsTerminal() {
			finished := lifetimeNow.Add(-time.Second)
			task.FinishedAt = &finished
		}
		task.UpdatedAt = lifetimeNow.Add(-time.Second)
		_, h, u := lifetimeGateway(t, task, Config{})
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut} {
			if rec := do(t, h, method, u); rec.Code != http.StatusGone {
				t.Errorf("%s %s: status = %d, want 410", state, method, rec.Code)
			}
		}
	}
}

// The other terminal states keep the grace period, for uploads racing the
// end-of-task report; its end belongs to the grace period.
func TestGraceKeptForOtherEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		grace, since time.Duration
		want         int
	}{
		"default, within":    {0, 5 * time.Minute, http.StatusTemporaryRedirect},
		"default, at end":    {0, 10 * time.Minute, http.StatusTemporaryRedirect},
		"default, after":     {0, 10*time.Minute + time.Second, http.StatusGone},
		"configured, within": {30 * time.Minute, 29 * time.Minute, http.StatusTemporaryRedirect},
		"configured, after":  {30 * time.Minute, 31 * time.Minute, http.StatusGone},
	} {
		t.Run(name, func(t *testing.T) {
			for _, state := range []domain.State{domain.StateComplete, domain.StateExecutorError, domain.StateSystemError, domain.StatePreempted} {
				task := activeTask()
				task.CreatedAt = lifetimeNow.Add(-time.Hour)
				task.State = state
				finished := lifetimeNow.Add(-tc.since)
				task.FinishedAt = &finished
				_, h, u := lifetimeGateway(t, task, Config{Grace: tc.grace})
				if rec := do(t, h, http.MethodPut, u); rec.Code != tc.want {
					t.Errorf("%s: status = %d, want %d", state, rec.Code, tc.want)
				}
			}
		})
	}
}

// expiryPresigner records the expiry of each presigned URL.
type expiryPresigner struct{ expiries []time.Duration }

func (p *expiryPresigner) Presign(_ context.Context, method, bucket, key string, expires time.Duration) (*url.URL, error) {
	p.expiries = append(p.expiries, expires)
	return &url.URL{Scheme: "http", Host: "s3.example.org", Path: "/" + bucket + "/" + key}, nil
}

func TestPresignExpiry(t *testing.T) {
	for name, tc := range map[string]struct {
		set, want time.Duration
	}{
		"default":    {0, 15 * time.Minute},
		"configured": {2 * time.Minute, 2 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			p := &expiryPresigner{}
			task := activeTask()
			gw, err := New(Config{PublicURL: "https://conquest.example.org", Secret: secret, Buckets: []string{"conquest"},
				PresignExpiry: tc.set}, tasks{"t1": task}, runIn(domain.StateRunning), p, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			h := routes(gw)
			for _, method := range []string{http.MethodGet, http.MethodPut} {
				key := "run/work/ab/.command.sh"
				if method == http.MethodPut {
					key = "run/work/ab/.exitcode"
				}
				if rec := do(t, h, method, taskURL(gw, "t1", "conquest", key)); rec.Code != http.StatusTemporaryRedirect {
					t.Fatalf("%s: status = %d", method, rec.Code)
				}
			}
			for _, e := range p.expiries {
				if e != tc.want {
					t.Errorf("expiries = %v, want %s each", p.expiries, tc.want)
					break
				}
			}
		})
	}
}

func TestNewRefusesNegativeLifetimes(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, cfg := range map[string]Config{
		"presign expiry":    {PresignExpiry: -time.Minute},
		"presign too long":  {PresignExpiry: MaxPresignExpiry + time.Second},
		"presign too short": {PresignExpiry: 500 * time.Millisecond},
		"grace":             {Grace: -time.Minute},
		"maximum lifetime":  {MaxLifetime: -time.Minute},
	} {
		cfg.PublicURL, cfg.Secret, cfg.Buckets = "https://x", secret, []string{"b"}
		if _, err := New(cfg, tasks{}, runIn(domain.StateRunning), &presigner{}, log); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	cfg := Config{PublicURL: "https://x", Secret: secret, Buckets: []string{"b"}, PresignExpiry: MaxPresignExpiry}
	if _, err := New(cfg, tasks{}, runIn(domain.StateRunning), &presigner{}, log); err != nil {
		t.Errorf("presign expiry at the maximum: %v", err)
	}
}

// A redirect near the end of a task's maximum lifetime presigns only for
// what remains of it, in whole seconds, so the presigned URL doesn't
// outlive the cap; with less than a second left, the request is refused.
func TestPresignExpiryCappedByMaxLifetime(t *testing.T) {
	for name, tc := range map[string]struct {
		remaining, want time.Duration // want 0: refused
	}{
		"far from the end": {time.Hour, 15 * time.Minute},
		"near the end":     {5 * time.Minute, 5 * time.Minute},
		"partial seconds":  {1500 * time.Millisecond, time.Second},
		"one second":       {time.Second, time.Second},
		"under a second":   {999 * time.Millisecond, 0},
		"last instant":     {time.Millisecond, 0},
	} {
		t.Run(name, func(t *testing.T) {
			p := &expiryPresigner{}
			task := activeTask()
			task.CreatedAt = lifetimeNow.Add(-(24*time.Hour - tc.remaining))
			gw, err := New(Config{PublicURL: "https://conquest.example.org", Secret: secret, Buckets: []string{"conquest"},
				MaxLifetime: 24 * time.Hour}, tasks{"t1": task}, runIn(domain.StateRunning), p, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			gw.now = func() time.Time { return lifetimeNow }
			rec := do(t, routes(gw), http.MethodPut, taskURL(gw, "t1", "conquest", "run/work/ab/.exitcode"))
			if tc.want == 0 {
				if rec.Code != http.StatusGone || len(p.expiries) != 0 {
					t.Errorf("status = %d, presigned %v; want 410 and nothing presigned", rec.Code, p.expiries)
				}
				return
			}
			if rec.Code != http.StatusTemporaryRedirect {
				t.Fatalf("status = %d", rec.Code)
			}
			if len(p.expiries) != 1 || p.expiries[0] != tc.want {
				t.Errorf("expiries = %v, want %s", p.expiries, tc.want)
			}
		})
	}
}

// The remaining lifetime is checked when the redirect is presigned: a
// request whose run-storage lookup takes it past the cap is refused, not
// presigned past it.
func TestPresignAfterSlowLookupRefused(t *testing.T) {
	task := activeTask()
	task.CreatedAt = lifetimeNow.Add(-(24*time.Hour - 2*time.Second))
	gw, shared, _ := newGatewayWith(t, task, Config{Secret: secret, MaxLifetime: 24 * time.Hour})
	clock := lifetimeNow
	gw.now = func() time.Time { return clock }
	store := &runStore{}
	gw.SetRunStorage(func(context.Context, *domain.Task) (string, RunStore, error) {
		clock = clock.Add(3 * time.Second) // the lookup outlasts the cap
		return "conquest", store, nil
	})
	rec := do(t, routes(gw), http.MethodPut, taskURL(gw, "t1", "conquest", "run/work/ab/.exitcode"))
	if rec.Code != http.StatusGone || len(store.calls) != 0 || len(shared.calls) != 0 {
		t.Errorf("status = %d, presigned %v %v; want 410 and nothing presigned", rec.Code, store.calls, shared.calls)
	}
}
