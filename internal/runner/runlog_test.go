package runner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anuragxxd/conquest/internal/objstore"
	"github.com/anuragxxd/conquest/internal/runlog"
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
	time.Sleep(100 * time.Millisecond)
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
	time.Sleep(50 * time.Millisecond)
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
	time.Sleep(50 * time.Millisecond)
	n := calls.Load()
	time.Sleep(100 * time.Millisecond)
	if calls.Load() != n {
		t.Errorf("uploads after cancel: %d, then %d", n, calls.Load())
	}
	stop()
}

// A stalled interval upload is cancelled after its timeout, so the next
// interval tries again.
func TestRunLogUploadsTimeOut(t *testing.T) {
	var calls, timedOut atomic.Int32
	stop := startRunLogUploadsGrace(context.Background(), time.Millisecond, time.Second, 20*time.Millisecond, func(ctx context.Context) error {
		calls.Add(1)
		select {
		case <-ctx.Done():
			timedOut.Add(1)
			return ctx.Err()
		case <-time.After(5 * time.Second):
			return nil
		}
	}, quiet())
	deadline := time.Now().Add(3 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	stop()
	if calls.Load() < 2 || timedOut.Load() < 1 {
		t.Errorf("%d uploads, %d timed out; want a timeout and another upload", calls.Load(), timedOut.Load())
	}
}

func TestRunLogUploadTimeout(t *testing.T) {
	for interval, want := range map[time.Duration]time.Duration{
		time.Second:      time.Minute,
		30 * time.Second: time.Minute,
		5 * time.Minute:  10 * time.Minute,
	} {
		if got := runLogUploadTimeout(interval); got != want {
			t.Errorf("%s: %s, want %s", interval, got, want)
		}
	}
}

func TestRunLogIntervalFromEnv(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"":      runlog.DefaultInterval,
		"10s":   10 * time.Second,
		"0":     0,
		"nope":  runlog.DefaultInterval, // a runner doesn't fail on it
		"500ms": runlog.DefaultInterval,
	} {
		t.Setenv(runlog.EnvInterval, value)
		if got := runLogInterval(quiet()); got != want {
			t.Errorf("%q: %s, want %s", value, got, want)
		}
	}
}

// stop lets an upload in flight finish within the grace period, and
// cancels it after.
func TestRunLogUploadsStopLetsAnUploadFinish(t *testing.T) {
	for name, tc := range map[string]struct {
		grace, upload time.Duration
		wantCancelled bool
	}{
		"within grace": {grace: time.Second, upload: 20 * time.Millisecond},
		"past grace":   {grace: 10 * time.Millisecond, upload: 5 * time.Second, wantCancelled: true},
	} {
		started := make(chan struct{}, 1)
		var cancelled, returned atomic.Bool
		stop := startRunLogUploadsGrace(context.Background(), time.Millisecond, tc.grace, time.Hour, func(ctx context.Context) error {
			defer returned.Store(true)
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-ctx.Done():
				cancelled.Store(true)
			case <-time.After(tc.upload):
			}
			return nil
		}, quiet())
		<-started
		begin := time.Now()
		stop()
		if !returned.Load() {
			t.Errorf("%s: stop returned before the upload did", name)
		}
		if cancelled.Load() != tc.wantCancelled || time.Since(begin) > 3*time.Second {
			t.Errorf("%s: cancelled %v after %s, want cancelled %v", name, cancelled.Load(), time.Since(begin), tc.wantCancelled)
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
	if _, err := putRunLog(context.Background(), putterFunc(func(ctx context.Context, bucket, key string, r io.Reader, size int64) error {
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

// The real S3 client retries an upload that failed transiently, so the
// run log must reach it as a body it can send again (regression: a body
// that can't seek was sent empty on the retry).
func TestPutRunLogSurvivesATransientS3Error(t *testing.T) {
	var mu sync.Mutex
	var puts int
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusNotImplemented)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		puts++
		if puts == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `<Error><Code>SlowDown</Code><Message>slow down</Message></Error>`)
			return
		}
		got = string(body)
		w.Header().Set("ETag", `"x"`)
	}))
	t.Cleanup(srv.Close)
	client, err := objstore.NewS3Client(objstore.S3Config{
		Endpoint: strings.TrimPrefix(srv.URL, "http://"), AccessKey: "k", SecretKey: "s", Region: "us-east-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(path, []byte("the run log\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := putRunLog(context.Background(), client, "run-bucket", "v1/run.log", path); err != nil {
		t.Fatalf("putRunLog: %v", err)
	}
	if puts != 2 || !strings.Contains(got, "\r\nthe run log\n\r\n") { // aws-chunked over http
		t.Errorf("%d puts, last body %q; want a retry with the whole log", puts, got)
	}
}

// recorder is a putter that records the order of events with run.
type recorder struct {
	mu     sync.Mutex
	events []string
	putErr error
}

func (r *recorder) add(e string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recorder) Put(ctx context.Context, _, _ string, rd io.Reader, _ int64) error {
	if ctx.Err() != nil {
		r.add("put cancelled")
		return ctx.Err()
	}
	data, _ := io.ReadAll(rd)
	r.add("put " + string(data))
	return r.putErr
}

// The helper runs the engine, uploads the log once more after it and
// returns the engine's error, whatever the uploads do; also when the
// runner is cancelled (SIGTERM) while the engine runs.
func TestRunWithRunLogUploads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(path, []byte("log"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := runLogTarget{Bucket: "run-bucket", Key: "v1/run.log", Path: path}
	engineErr := errors.New("engine failed")
	for name, tc := range map[string]struct {
		clientErr error
		putErr    error
		cancel    bool
		want      string
	}{
		"final upload after the engine": {want: "run|put log"},
		"runner cancelled":              {cancel: true, want: "run|put log"},
		"upload fails":                  {putErr: errors.New("s3 down"), want: "run|put log"},
		"no client":                     {clientErr: errors.New("bad endpoint"), want: "run"},
	} {
		t.Setenv(runlog.EnvInterval, "0")
		rec := &recorder{putErr: tc.putErr}
		orig := newRunLogClient
		newRunLogClient = func(string, string) (putter, error) {
			if tc.clientErr != nil {
				return nil, tc.clientErr
			}
			return rec, nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		err := runWithRunLogUploads(ctx, target, quiet(), func() error {
			rec.add("run")
			if tc.cancel {
				cancel()
			}
			return engineErr
		})
		cancel()
		newRunLogClient = orig
		if !errors.Is(err, engineErr) || strings.Join(rec.events, "|") != tc.want {
			t.Errorf("%s: err %v, events %q; want the engine's error and %q", name, err, rec.events, tc.want)
		}
	}
}
