package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// objects records what was uploaded, by bucket/key.
type objects map[string]string

func (o objects) Put(_ context.Context, bucket, key string, r io.Reader, size int64) error {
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

func logTo(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, nil))
}

const prefix = "v1/workflow-runs/run-1/outputs/co2footprint/"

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

	objs := objects{}
	var logs bytes.Buffer
	uploadCO2FootprintFiles(context.Background(), objs, "bucket", prefix, dir, logTo(&logs))
	want := objects{"bucket/" + prefix + "co2footprint_trace.txt": "trace", "bucket/" + prefix + "co2footprint_summary.txt": "summary"}
	if len(objs) != len(want) || objs["bucket/"+prefix+"co2footprint_trace.txt"] != "trace" || objs["bucket/"+prefix+"co2footprint_summary.txt"] != "summary" {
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
	objs := objects{}
	var logs bytes.Buffer
	uploadCO2FootprintFiles(context.Background(), objs, "bucket", prefix, dir, logTo(&logs))
	if _, ok := objs["bucket/"+prefix+"co2footprint_report.html"]; ok {
		t.Error("oversized file uploaded")
	}
	if len(objs["bucket/"+prefix+"co2footprint_trace.txt"]) != maxCO2FootprintFile {
		t.Error("file of exactly the limit not uploaded")
	}
	if !strings.Contains(logs.String(), "co2footprint_report.html") {
		t.Errorf("log doesn't name the oversized file:\n%s", logs.String())
	}
}

// Without the directory (the plugin wrote nothing), nothing is uploaded.
func TestUploadCO2FootprintFilesNone(t *testing.T) {
	objs := objects{}
	var logs bytes.Buffer
	uploadCO2FootprintFiles(context.Background(), objs, "bucket", prefix, filepath.Join(t.TempDir(), "missing"), logTo(&logs))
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
	objs := objects{}
	var logs bytes.Buffer
	uploadCO2FootprintFiles(context.Background(), objs, "bucket", prefix, link, logTo(&logs))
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
	objs := objects{}
	failing := putterFunc(func(ctx context.Context, bucket, key string, r io.Reader, size int64) error {
		if strings.HasSuffix(key, "trace.txt") {
			return errors.New("denied")
		}
		return objs.Put(ctx, bucket, key, r, size)
	})
	var logs bytes.Buffer
	uploadCO2FootprintFiles(context.Background(), failing, "bucket", prefix, dir, logTo(&logs))
	if len(objs) != 1 || !strings.Contains(logs.String(), "denied") {
		t.Errorf("uploaded %v; log:\n%s", objs, logs.String())
	}
}

// The files are uploaded after the engine ends, also when it failed.
func TestAfterEngine(t *testing.T) {
	uploaded := 0
	runErr := errors.New("nextflow failed")
	err := afterEngine(func() error { return runErr }, func() { uploaded++ })()
	if !errors.Is(err, runErr) || uploaded != 1 {
		t.Errorf("err %v, uploaded %d times", err, uploaded)
	}
	if err := afterEngine(func() error { return nil }, func() { uploaded++ })(); err != nil || uploaded != 2 {
		t.Errorf("err %v, uploaded %d times", err, uploaded)
	}
}

func TestOutputsKeyPrefix(t *testing.T) {
	got, err := outputsKeyPrefix("s3://bucket/v1/workflow-runs/run-1/outputs/", "bucket")
	if err != nil || got != "v1/workflow-runs/run-1/outputs/" {
		t.Errorf("%q, %v", got, err)
	}
	for _, bad := range []string{"s3://other/v1/x/", "file:///tmp/", "s3://bucket", "s3://bucket/../x/"} {
		if _, err := outputsKeyPrefix(bad, "bucket"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
