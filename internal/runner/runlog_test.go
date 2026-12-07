package runner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// The run log goes up at every interval until stop, which waits for an
// upload in flight, so that nothing uploads after it returns.
func TestRunLogUploadsAtIntervalsUntilStopped(t *testing.T) {
	var calls atomic.Int32
	var inFlight atomic.Bool
	stop := startRunLogUploads(context.Background(), 5*time.Millisecond, func(context.Context) error {
		inFlight.Store(true)
		defer inFlight.Store(false)
		calls.Add(1)
		time.Sleep(10 * time.Millisecond)
		return errors.New("failures don't stop the uploads")
	}, quiet())

	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	stop()
	if inFlight.Load() {
		t.Fatal("stop returned while an upload was in flight")
	}
	n := calls.Load()
	if n < 2 {
		t.Fatalf("%d uploads, want at least 2", n)
	}
	time.Sleep(30 * time.Millisecond)
	if calls.Load() != n {
		t.Errorf("uploads after stop: %d, then %d", n, calls.Load())
	}
	stop() // idempotent
}

// An interval of zero or less uploads nothing before the end.
func TestRunLogUploadsOff(t *testing.T) {
	var calls atomic.Int32
	stop := startRunLogUploads(context.Background(), 0, func(context.Context) error {
		calls.Add(1)
		return nil
	}, quiet())
	time.Sleep(10 * time.Millisecond)
	stop()
	if calls.Load() != 0 {
		t.Errorf("%d uploads, want none", calls.Load())
	}
}

// A cancelled context stops the uploads too.
func TestRunLogUploadsStopWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	stop := startRunLogUploads(ctx, time.Millisecond, func(context.Context) error {
		calls.Add(1)
		return nil
	}, quiet())
	cancel()
	time.Sleep(10 * time.Millisecond)
	n := calls.Load()
	time.Sleep(10 * time.Millisecond)
	if calls.Load() != n {
		t.Errorf("uploads after cancel: %d, then %d", n, calls.Load())
	}
	stop()
}

func TestRunLogIntervalFromEnv(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"":      DefaultRunLogInterval,
		"10s":   10 * time.Second,
		"0":     0,
		"0s":    0,
		"nope":  DefaultRunLogInterval,
		"-5s":   DefaultRunLogInterval,
		" 1m ":  time.Minute,
		"500ms": 500 * time.Millisecond,
	} {
		t.Setenv(EnvRunLogInterval, value)
		if got := runLogInterval(quiet()); got != want {
			t.Errorf("%q: %s, want %s", value, got, want)
		}
	}
}

// putClient records one Put.
type putClient struct {
	mu   sync.Mutex
	key  string
	data string
	size int64
}

func (c *putClient) Put(_ context.Context, _, key string, r io.Reader, size int64) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.key, c.data, c.size = key, string(data), size
	return nil
}

// The upload sends the log as it was when it started, never more than the
// size it announced, although the engine keeps writing to it.
func TestPutRunLogSendsTheSizeItAnnounces(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(path, []byte("line 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &putClient{}
	growing := func(r io.Reader) io.Reader {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString("line 2\n"); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if err := putRunLog(context.Background(), putterFunc(func(ctx context.Context, bucket, key string, r io.Reader, size int64) error {
		return c.Put(ctx, bucket, key, growing(r), size)
	}), "b", "v1/run.log", path); err != nil {
		t.Fatal(err)
	}
	if c.key != "v1/run.log" || c.data != "line 1\n" || c.size != int64(len("line 1\n")) {
		t.Errorf("put %q: %q (%d bytes announced)", c.key, c.data, c.size)
	}
}

type putterFunc func(ctx context.Context, bucket, key string, r io.Reader, size int64) error

func (f putterFunc) Put(ctx context.Context, bucket, key string, r io.Reader, size int64) error {
	return f(ctx, bucket, key, r, size)
}
