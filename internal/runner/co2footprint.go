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
	"syscall"
	"time"

	nfengine "github.com/anuragxxd/conquest/internal/engine/nextflow"
)

// maxCO2FootprintFile is the largest nf-co2footprint file the runner
// uploads (16 MiB); larger ones are skipped.
const maxCO2FootprintFile = 16 << 20

// afterEngine returns run followed by after, whatever run's outcome: the
// plugin's files are uploaded also after a failed run.
func afterEngine(run func() error, after func()) func() error {
	return func() error {
		err := run()
		after()
		return err
	}
}

// outputsKeyPrefix returns the key prefix of the run's outputs from their
// URI (s3://<bucket>/<prefix>/), which must be in bucket.
func outputsKeyPrefix(outputsURI, bucket string) (string, error) {
	rest, ok := strings.CutPrefix(outputsURI, "s3://"+bucket+"/")
	if !ok || rest == "" || strings.Contains(rest, "..") {
		return "", fmt.Errorf("outputs %q are not a prefix in bucket %s", outputsURI, bucket)
	}
	return strings.TrimSuffix(rest, "/") + "/", nil
}

// co2UploadTimeout bounds the upload of the plugin's files, which runs
// after the final run log upload, also after the runner was cancelled:
// with that upload and stopGrace it fits within Kubernetes' default
// termination grace period of 30s.
const co2UploadTimeout = 10 * time.Second

// uploadCO2Footprint uploads the plugin's files to the run's outputs
// (<outputs>/co2footprint/), with the runner's credentials, as for the run
// log. Failures are logged; the run's outcome doesn't change.
func uploadCO2Footprint(ctx context.Context, cfg Config, log *slog.Logger) {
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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), co2UploadTimeout)
	defer cancel()
	uploadCO2FootprintFiles(ctx, client, cfg.S3Bucket, prefix+"co2footprint/", nfengine.CO2FootprintDir, log)
}

// uploadCO2FootprintFiles uploads the plugin's files (nfengine.
// CO2FootprintFiles) from dir to keyPrefix in bucket. The run's own code
// (local processes) can write dir, so the runner reads nothing else in
// it, and only regular files of at most maxCO2FootprintFile: dir and each
// file are opened without following a symlink, a file without blocking
// on a FIFO, and checked on the open descriptor. Anything else, and
// failed uploads, are logged and skipped.
func uploadCO2FootprintFiles(ctx context.Context, client putter, bucket, keyPrefix, dir string, log *slog.Logger) {
	dirfd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			log.Info("no nf-co2footprint files", "dir", dir)
		} else {
			log.Warn("nf-co2footprint files skipped", "dir", dir, "err", describeOpenErr(err))
		}
		return
	}
	defer syscall.Close(dirfd)
	for _, f := range nfengine.CO2FootprintFiles {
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
	case errors.Is(err, syscall.ELOOP):
		return errors.New("a symlink")
	case errors.Is(err, syscall.ENOTDIR):
		// also a symlink opened with O_DIRECTORY|O_NOFOLLOW
		return errors.New("not a directory (or a symlink)")
	}
	return err
}

// readCO2FootprintFile reads name in dirfd: a regular file of at most
// maxCO2FootprintFile.
func readCO2FootprintFile(dirfd int, name string) ([]byte, error) {
	fd, err := syscall.Openat(dirfd, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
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
