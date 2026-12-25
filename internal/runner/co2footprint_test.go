package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

// co2Objects records what was uploaded, by bucket/key.
type co2Objects map[string]string

func (o co2Objects) Put(_ context.Context, bucket, key string, r io.Reader, size int64) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if int64(len(b)) != size {
		return errors.New("size mismatch")
	}
	o[bucket+"/"+key] = string(b)
	return nil
}

func co2Log(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, nil))
}

const co2KeyPrefix = "v1/workflow-runs/run-1/outputs/co2footprint/"

// The plugin's files go to the run's outputs; only regular files of at
// most maxCO2FootprintFile, never through a symlink or from a FIFO, and
// other files in the directory not at all.
func TestUploadCO2FootprintFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("co2footprint_trace.txt", "trace")
	write("co2footprint_summary.txt", "summary")
	write("other.txt", "not ours")
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "co2footprint_report.html")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "co2footprint_data.yaml"), 0o644); err != nil {
		t.Fatal(err)
	}

	objs := co2Objects{}
	var logs bytes.Buffer
	uploadCO2FootprintFiles(context.Background(), objs, "bucket", co2KeyPrefix, dir, co2Log(&logs))
	want := co2Objects{"bucket/" + co2KeyPrefix + "co2footprint_trace.txt": "trace", "bucket/" + co2KeyPrefix + "co2footprint_summary.txt": "summary"}
	if !reflect.DeepEqual(objs, want) {
		t.Errorf("uploaded %v, want %v", objs, want)
	}
	for _, s := range []string{"co2footprint_report.html", "co2footprint_data.yaml"} {
		if !strings.Contains(logs.String(), s) || !strings.Contains(logs.String(), "skipped") {
			t.Errorf("log doesn't say %s was skipped:\n%s", s, logs.String())
		}
	}
}

func TestUploadCO2FootprintFilesTooLarge(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "co2footprint_report.html"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxCO2FootprintFile + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.WriteFile(filepath.Join(dir, "co2footprint_trace.txt"), bytes.Repeat([]byte("x"), maxCO2FootprintFile), 0o644); err != nil {
		t.Fatal(err)
	}
	objs := co2Objects{}
	var logs bytes.Buffer
	uploadCO2FootprintFiles(context.Background(), objs, "bucket", co2KeyPrefix, dir, co2Log(&logs))
	if _, ok := objs["bucket/"+co2KeyPrefix+"co2footprint_report.html"]; ok {
		t.Error("oversized file uploaded")
	}
	if len(objs["bucket/"+co2KeyPrefix+"co2footprint_trace.txt"]) != maxCO2FootprintFile {
		t.Error("file of exactly the limit not uploaded")
	}
	if !strings.Contains(logs.String(), "co2footprint_report.html") {
		t.Errorf("log doesn't name the oversized file:\n%s", logs.String())
	}
}

// Without the directory (the plugin wrote nothing), nothing is uploaded.
func TestUploadCO2FootprintFilesNone(t *testing.T) {
	objs := co2Objects{}
	var logs bytes.Buffer
	uploadCO2FootprintFiles(context.Background(), objs, "bucket", co2KeyPrefix, filepath.Join(t.TempDir(), "missing"), co2Log(&logs))
	if len(objs) != 0 {
		t.Errorf("uploaded %v", objs)
	}
}

// A symlinked directory is not followed.
func TestUploadCO2FootprintFilesDirSymlink(t *testing.T) {
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "co2footprint_trace.txt"), []byte("trace"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "co2footprint")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	objs := co2Objects{}
	var logs bytes.Buffer
	uploadCO2FootprintFiles(context.Background(), objs, "bucket", co2KeyPrefix, link, co2Log(&logs))
	if len(objs) != 0 || !strings.Contains(logs.String(), "symlink") {
		t.Errorf("uploaded %v; log:\n%s", objs, logs.String())
	}
}

// A failed upload is logged; the others go on.
func TestUploadCO2FootprintFilesPutFails(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"co2footprint_trace.txt", "co2footprint_summary.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	objs := co2Objects{}
	failing := putterFunc(func(ctx context.Context, bucket, key string, r io.Reader, size int64) error {
		if strings.HasSuffix(key, "trace.txt") {
			return errors.New("denied")
		}
		return objs.Put(ctx, bucket, key, r, size)
	})
	var logs bytes.Buffer
	uploadCO2FootprintFiles(context.Background(), failing, "bucket", co2KeyPrefix, dir, co2Log(&logs))
	if len(objs) != 1 || !strings.Contains(logs.String(), "denied") {
		t.Errorf("uploaded %v; log:\n%s", objs, logs.String())
	}
}

// The upload runs only for a run with a preset, after the engine ends,
// also when it failed; the engine's error is returned.
func TestWithCO2Upload(t *testing.T) {
	uploaded := 0
	upload := func() { uploaded++ }
	runErr := errors.New("nextflow failed")
	if err := withCO2Upload(func() error { return runErr }, true, upload)(); !errors.Is(err, runErr) || uploaded != 1 {
		t.Errorf("failed run: err %v, uploaded %d times", err, uploaded)
	}
	if err := withCO2Upload(func() error { return nil }, true, upload)(); err != nil || uploaded != 2 {
		t.Errorf("run: err %v, uploaded %d times", err, uploaded)
	}
	if err := withCO2Upload(func() error { return runErr }, false, upload)(); !errors.Is(err, runErr) || uploaded != 2 {
		t.Errorf("no preset: err %v, uploaded %d times", err, uploaded)
	}
}

// uploadCO2Footprint uploads to <outputs>/co2footprint/ in the run's bucket
// with the runner's client, and nothing for outputs outside it.
func TestUploadCO2Footprint(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "co2footprint_trace.txt"), []byte("trace"), 0o644); err != nil {
		t.Fatal(err)
	}
	objs := co2Objects{}
	orig := newRunLogClient
	t.Cleanup(func() { newRunLogClient = orig })
	newRunLogClient = func(string, string) (putter, error) { return objs, nil }
	cfg := Config{S3Bucket: "bucket", OutputDirPrefix: "s3://bucket/v1/workflow-runs/run-1/outputs/"}
	var logs bytes.Buffer
	uploadCO2Footprint(context.Background(), cfg, dir, co2Log(&logs))
	if want := (co2Objects{"bucket/" + co2KeyPrefix + "co2footprint_trace.txt": "trace"}); !reflect.DeepEqual(objs, want) {
		t.Errorf("uploaded %v, want %v", objs, want)
	}

	objs = co2Objects{}
	cfg.OutputDirPrefix = "s3://other/v1/workflow-runs/run-1/outputs/"
	uploadCO2Footprint(context.Background(), cfg, dir, co2Log(&logs))
	if len(objs) != 0 || !strings.Contains(logs.String(), "failed to upload nf-co2footprint files") {
		t.Errorf("uploaded %v; log:\n%s", objs, logs.String())
	}
}

// A cancelled context stops the upload before the next file.
func TestUploadCO2FootprintFilesCancelled(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "co2footprint_trace.txt"), []byte("trace"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	objs := co2Objects{}
	var logs bytes.Buffer
	uploadCO2FootprintFiles(ctx, objs, "bucket", co2KeyPrefix, dir, co2Log(&logs))
	if len(objs) != 0 || !strings.Contains(logs.String(), "not uploaded") {
		t.Errorf("uploaded %v; log:\n%s", objs, logs.String())
	}
}

func TestOutputsKeyPrefix(t *testing.T) {
	got, err := outputsKeyPrefix("s3://bucket/v1/workflow-runs/run-1/outputs/", "bucket")
	if err != nil || got != "v1/workflow-runs/run-1/outputs/" {
		t.Errorf("%q, %v", got, err)
	}
	for _, bad := range []string{"s3://other/v1/x/", "file:///tmp/", "s3://bucket", "s3://bucket/", "s3://bucket/../x/"} {
		if _, err := outputsKeyPrefix(bad, "bucket"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The upload outlives the runner's context: a long bound while the runner
// runs, a short one once it is stopped, also when that comes during the
// upload.
func TestCO2UploadContext(t *testing.T) {
	stopped, cancelStopped := context.WithCancel(context.Background())
	cancelStopped()
	ctx, cancel := co2UploadContext(stopped, time.Hour, time.Minute)
	if d, ok := ctx.Deadline(); !ok || ctx.Err() != nil || time.Until(d) > time.Minute || time.Until(d) < 50*time.Second {
		t.Errorf("stopped runner: err %v, deadline in %v, want about a minute", ctx.Err(), time.Until(d))
	}
	cancel()

	parent, stop := context.WithCancel(context.Background())
	ctx, cancel = co2UploadContext(parent, time.Hour, 50*time.Millisecond)
	defer cancel()
	if d, ok := ctx.Deadline(); !ok || time.Until(d) < 59*time.Minute {
		t.Errorf("running: deadline in %v, want about an hour", time.Until(d))
	}
	time.Sleep(100 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("ended while the runner runs")
	}
	stop()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("still running 5s after the runner was stopped")
	}
}
