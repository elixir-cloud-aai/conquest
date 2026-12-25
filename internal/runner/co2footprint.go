package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"time"

	nfengine "github.com/anuragxxd/conquest/internal/engine/nextflow"
	"golang.org/x/sys/unix"
)

// maxCO2FootprintFile is the largest nf-co2footprint file the runner
// uploads (16 MiB); larger ones are skipped.
const maxCO2FootprintFile = 16 << 20

// The upload relies on openat and O_NOFOLLOW/O_DIRECTORY
// (golang.org/x/sys/unix): Unix only, which runner pods are.

// withCO2Upload returns run, followed by upload whatever run's outcome
// when the run has an nf-co2footprint preset: the plugin's files are
// uploaded also after a failed run.
func withCO2Upload(run func() error, preset bool, upload func()) func() error {
	if !preset {
		return run
	}
	return func() error {
		err := run()
		upload()
		return err
	}
}

// outputsKeyPrefix returns the key prefix of the run's outputs from their
// URI (s3://<bucket>/<prefix>/), which must be in bucket.
func outputsKeyPrefix(outputsURI, bucket string) (string, error) {
	rest, err := s3KeyFromURI(outputsURI, bucket)
	if err != nil {
		return "", err
	}
	if rest == "" || strings.Contains(rest, "..") {
		return "", fmt.Errorf("outputs %q are not a prefix in bucket %s", outputsURI, bucket)
	}
	return strings.TrimSuffix(rest, "/") + "/", nil
}

// co2UploadTimeout bounds the upload of the plugin's files once the
// runner is stopped (cancelled), also when the stop comes during the
// upload. With the final run log upload (finalUploadTimeout) and stopGrace
// it leaves a few seconds of Kubernetes' default termination grace period
// of 30s for creating the client and exiting. The README (Run files) names
// the resulting 5 s.
const co2UploadTimeout = 30*time.Second - stopGrace - finalUploadTimeout - 5*time.Second

// co2UploadTimeoutRunning bounds the upload when the runner wasn't stopped.
const co2UploadTimeoutRunning = 2 * time.Minute

// co2UploadContext returns the context of the upload: it outlives
// parent, ends running after it starts, and stopped after parent ends
// (at once if parent has ended already).
func co2UploadContext(parent context.Context, running, stopped time.Duration) (context.Context, context.CancelFunc) {
	if parent.Err() != nil {
		return context.WithTimeout(context.WithoutCancel(parent), stopped)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), running)
	stopTimer := context.AfterFunc(parent, func() {
		t := time.AfterFunc(stopped, cancel)
		context.AfterFunc(ctx, func() { t.Stop() })
	})
	return ctx, func() {
		stopTimer()
		cancel()
	}
}

// uploadCO2Footprint uploads the plugin's files to the run's outputs
// (<outputs>/co2footprint/), with the runner's credentials, as for the run
// log. Failures are logged; the run's outcome doesn't change.
func uploadCO2Footprint(ctx context.Context, cfg Config, dir string, log *slog.Logger) {
	prefix, err := outputsKeyPrefix(cfg.OutputDirPrefix, cfg.S3Bucket)
	if err != nil {
		log.Error("failed to upload nf-co2footprint files", "err", err)
		return
	}
	client, err := newRunLogClient(cfg.S3Endpoint, cfg.S3Region)
	if err != nil {
		log.Error("failed to upload nf-co2footprint files", "err", fmt.Errorf("create S3 client: %w", err))
		return
	}
	ctx, cancel := co2UploadContext(ctx, co2UploadTimeoutRunning, co2UploadTimeout)
	defer cancel()
	uploadCO2FootprintFiles(ctx, client, cfg.S3Bucket, prefix+"co2footprint/", dir, log)
}

// uploadCO2FootprintFiles uploads the plugin's files (nfengine.
// CO2FootprintFiles) from dir to keyPrefix in bucket. The run's own code
// (local processes) can write dir, so the runner reads nothing else in
// it, and only regular files of at most maxCO2FootprintFile: dir and each
// file are opened without following a symlink, a file without blocking
// on a FIFO, and checked on the open descriptor. Anything else, and
// failed uploads, are logged and skipped.
func uploadCO2FootprintFiles(ctx context.Context, client putter, bucket, keyPrefix, dir string, log *slog.Logger) {
	dirfd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			log.Info("no nf-co2footprint files", "dir", dir)
		} else {
			log.Warn("nf-co2footprint files skipped", "dir", dir, "err", describeOpenErr(err))
		}
		return
	}
	defer unix.Close(dirfd)
	for _, f := range nfengine.CO2FootprintFiles {
		if ctx.Err() != nil {
			log.Error("nf-co2footprint files not uploaded", "from", f.Name, "err", ctx.Err())
			return
		}
		body, err := readCO2FootprintFile(dirfd, f.Name)
		if errors.Is(err, fs.ErrNotExist) {
			log.Info("nf-co2footprint file not written", "file", f.Name)
			continue
		}
		if err != nil {
			log.Warn("nf-co2footprint file skipped", "file", f.Name, "err", err)
			continue
		}
		key := keyPrefix + f.Name
		if err := client.Put(ctx, bucket, key, bytes.NewReader(body), int64(len(body))); err != nil {
			log.Error("failed to upload nf-co2footprint file", "file", f.Name, "key", key, "err", err)
			continue
		}
		log.Info("uploaded nf-co2footprint file", "file", f.Name, "key", key, "size", len(body))
	}
}

func describeOpenErr(err error) error {
	switch {
	case errors.Is(err, unix.ELOOP):
		return errors.New("a symlink")
	case errors.Is(err, unix.ENOTDIR):
		// also a symlink opened with O_DIRECTORY|O_NOFOLLOW
		return errors.New("not a directory (or a symlink)")
	}
	return err
}

// readCO2FootprintFile reads name in dirfd: a regular file of at most
// maxCO2FootprintFile.
func readCO2FootprintFile(dirfd int, name string) ([]byte, error) {
	fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, fs.ErrNotExist
		}
		return nil, describeOpenErr(err)
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file (%s)", fi.Mode().Type())
	}
	if fi.Size() > maxCO2FootprintFile {
		return nil, fmt.Errorf("larger than %d bytes", maxCO2FootprintFile)
	}
	body, err := io.ReadAll(io.LimitReader(f, maxCO2FootprintFile+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxCO2FootprintFile {
		return nil, fmt.Errorf("larger than %d bytes", maxCO2FootprintFile)
	}
	return body, nil
}
