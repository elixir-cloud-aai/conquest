package runner

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/anuragxxd/conquest/internal/objstore"
	"github.com/anuragxxd/conquest/internal/runlog"
)

func newS3Client(endpoint, region string) (objstore.Client, error) {
	useSSL := strings.HasPrefix(endpoint, "https://")
	cleanEndpoint := strings.TrimPrefix(strings.TrimPrefix(endpoint, "https://"), "http://")

	return objstore.NewS3Client(objstore.S3Config{
		Endpoint:  cleanEndpoint,
		AccessKey: os.Getenv("AWS_ACCESS_KEY_ID"),
		SecretKey: os.Getenv("AWS_SECRET_ACCESS_KEY"),
		Region:    region,
		UseSSL:    useSSL,
	})
}

// putter is the part of objstore.Client that the runner's uploads (run
// log, nf-co2footprint files) need.
type putter interface {
	Put(ctx context.Context, bucket, key string, r io.Reader, size int64) error
}

// putRunLog uploads the log as it is when the upload starts: the engine
// may still be writing to it, so it sends no more than the size it
// announces, as a section the S3 client can seek in to retry.
// It returns the size it uploaded.
func putRunLog(ctx context.Context, client putter, bucket, key, logPath string) (int64, error) {
	f, err := os.Open(logPath)
	if err != nil {
		return 0, fmt.Errorf("open log file: %w", err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return 0, fmt.Errorf("stat log file: %w", err)
	}

	if err := client.Put(ctx, bucket, key, io.NewSectionReader(f, 0, fi.Size()), fi.Size()); err != nil {
		return 0, fmt.Errorf("upload run log: %w", err)
	}
	return fi.Size(), nil
}

// newRunLogClient returns the client runners upload the run log with;
// tests replace it.
var newRunLogClient = func(endpoint, region string) (putter, error) {
	return newS3Client(endpoint, region)
}

// runLogTarget is where a runner uploads its run log.
type runLogTarget struct {
	Endpoint, Bucket, Region string
	RunID, Key, Path         string
}

// runWithRunLogUploads runs the engine (run), uploads the run log every
// runlog.EnvInterval meanwhile, so that callers see the log so far, and
// once more after the engine exits: that last upload is authoritative.
// It returns run's error; upload failures are logged.
func runWithRunLogUploads(ctx context.Context, t runLogTarget, log *slog.Logger, run func() error) error {
	client, err := newRunLogClient(t.Endpoint, t.Region)
	if err != nil {
		log.Error("failed to upload run log", "err", fmt.Errorf("create S3 client: %w", err))
		return run()
	}
	stop := startRunLogUploads(ctx, runLogInterval(log), func(ctx context.Context) error {
		_, err := putRunLog(ctx, client, t.Bucket, t.Key, t.Path)
		return err
	}, log)
	runErr := run()
	stop()
	// Upload the run log regardless of success or failure, also when the
	// runner was cancelled (SIGTERM) while the engine ran.
	finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalUploadTimeout)
	defer cancel()
	if size, err := putRunLog(finalCtx, client, t.Bucket, t.Key, t.Path); err != nil {
		log.Error("failed to upload run log", "err", err)
	} else {
		log.Info("uploaded run log", "run_id", t.RunID, "key", t.Key, "size", size)
	}
	return runErr
}

// runLogInterval returns the interval of runlog.EnvInterval; the default
// if it is invalid (a runner doesn't fail on it; the server rejects such
// values at startup).
func runLogInterval(log *slog.Logger) time.Duration {
	d, err := runlog.ParseInterval(os.Getenv(runlog.EnvInterval))
	if err != nil {
		log.Warn("invalid run log interval, using the default", "err", err, "default", runlog.DefaultInterval)
		return runlog.DefaultInterval
	}
	return d
}

// finalUploadTimeout bounds the final run log upload, which runs even
// after the runner was cancelled; it fits within Kubernetes' default
// termination grace period of 30s, after the stop grace below.
const finalUploadTimeout = 15 * time.Second

// runLogUploadTimeout bounds one interval upload, so that a stalled
// request doesn't hold back the next ones: twice the interval, at least
// a minute.
func runLogUploadTimeout(interval time.Duration) time.Duration {
	return max(2*interval, time.Minute)
}

// stopGrace is how long stopping waits for an upload in flight before it
// cancels it, so that a cancelled multipart upload is rarely left behind.
const stopGrace = 5 * time.Second

// startRunLogUploads calls upload every interval (off if interval <= 0)
// until ctx ends or stop is called. stop lets an upload in flight finish
// (cancelling it after stopGrace) and returns once nothing uploads: an
// upload after it returns, the final one, is the last. Each upload is
// cancelled after runLogUploadTimeout. Failures are logged; the next
// interval tries again.
func startRunLogUploads(ctx context.Context, interval time.Duration, upload func(context.Context) error, log *slog.Logger) (stop func()) {
	return startRunLogUploadsGrace(ctx, interval, stopGrace, runLogUploadTimeout(interval), upload, log)
}

func startRunLogUploadsGrace(ctx context.Context, interval, grace, timeout time.Duration, upload func(context.Context) error, log *slog.Logger) (stop func()) {
	if interval <= 0 {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	stopping := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopping:
				return
			case <-ticker.C:
				// select picks at random when stop and a tick come together:
				// never start an upload after stop
				select {
				case <-stopping:
					return
				default:
				}
				uctx, ucancel := context.WithTimeout(ctx, timeout)
				err := upload(uctx)
				ucancel()
				if err != nil && ctx.Err() == nil {
					log.Warn("failed to upload run log so far", "err", err)
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stopping)
			select {
			case <-done:
			case <-time.After(grace):
				cancel()
				<-done
			}
			cancel()
		})
	}
}

func uploadDirectory(ctx context.Context, client objstore.Client, bucket, keyPrefix, dir string, skip map[string]struct{}) error {
	entries := make([]string, 0)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			for prefix := range skip {
				if rel == prefix || strings.HasPrefix(rel, prefix+"/") {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if _, ok := skip[rel]; ok {
			return nil
		}
		entries = append(entries, rel)
		return nil
	})
	if err != nil {
		return fmt.Errorf("walk directory %s: %w", dir, err)
	}

	sort.Strings(entries)
	for _, rel := range entries {
		localPath := filepath.Join(dir, filepath.FromSlash(rel))
		if err := uploadFile(ctx, client, bucket, strings.TrimSuffix(keyPrefix, "/")+"/"+rel, localPath); err != nil {
			return err
		}
	}

	return nil
}

func uploadFile(ctx context.Context, client objstore.Client, bucket, key, localPath string) error {
	f, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("open %s: %w", localPath, err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", localPath, err)
	}

	if err := client.Put(ctx, bucket, key, f, fi.Size()); err != nil {
		return fmt.Errorf("upload %s to %s: %w", localPath, key, err)
	}
	return nil
}

func prepareGitCheckout(ctx context.Context, repoURL, revision, dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove existing workflow directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return fmt.Errorf("create workflow parent directory: %w", err)
	}

	// Clone to a temp directory first, then copy to the target. This is
	// required for S3-backed FUSE mounts (objectfs/GeeseFS) where git's
	// internal chmod()/utime() calls fail with EPERM.
	tmpDir, err := os.MkdirTemp("", "conquest-git-*")
	if err != nil {
		return fmt.Errorf("create temp dir for git clone: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	cloneDir := filepath.Join(tmpDir, "repo")

	clone := exec.CommandContext(ctx, "git", "clone", repoURL, cloneDir)
	clone.Stdout = io.Discard
	clone.Stderr = os.Stderr
	if err := clone.Run(); err != nil {
		return fmt.Errorf("git clone %s: %w", repoURL, err)
	}

	checkout := exec.CommandContext(ctx, "git", "checkout", revision)
	checkout.Dir = cloneDir
	checkout.Stdout = io.Discard
	checkout.Stderr = os.Stderr
	if err := checkout.Run(); err != nil {
		return fmt.Errorf("git checkout %s: %w", revision, err)
	}

	submodules := exec.CommandContext(ctx, "git", "submodule", "update", "--init", "--recursive")
	submodules.Dir = cloneDir
	submodules.Stdout = io.Discard
	submodules.Stderr = os.Stderr
	if err := submodules.Run(); err != nil {
		return fmt.Errorf("git submodule update: %w", err)
	}

	// Capture git-tracked file list while .git is on a real filesystem.
	// Write it as .conquest-git-ls-files so callers don't need a .git dir.
	lsFiles := exec.CommandContext(ctx, "git", "ls-files", "--recurse-submodules")
	lsFiles.Dir = cloneDir
	lsOut, err := lsFiles.Output()
	if err == nil && len(lsOut) > 0 {
		_ = os.WriteFile(filepath.Join(cloneDir, ".conquest-git-ls-files"), lsOut, 0644)
	}

	// Remove .git before copying — saves significant S3 transfer for large
	// repos and avoids git lock file issues on FUSE mounts.
	_ = os.RemoveAll(filepath.Join(cloneDir, ".git"))

	// Copy the working tree to the target directory.
	cp := exec.CommandContext(ctx, "cp", "-r", cloneDir+"/.", dir)
	cp.Stdout = io.Discard
	cp.Stderr = os.Stderr
	if err := cp.Run(); err != nil {
		return fmt.Errorf("copy checkout to workspace: %w", err)
	}

	return nil
}

func trackedWorkflowFiles(ctx context.Context, dir string) ([]string, error) {
	// Prefer pre-computed index (written by prepareGitCheckout for FUSE
	// mounts where .git is not copied to the workspace).
	cachedPath := filepath.Join(dir, ".conquest-git-ls-files")
	output, err := os.ReadFile(cachedPath)
	if err != nil {
		// Fall back to live git ls-files when .git is available.
		cmd := exec.CommandContext(ctx, "git", "ls-files", "--recurse-submodules")
		cmd.Dir = dir
		output, err = cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git ls-files: %w", err)
		}
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	files := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		files = append(files, filepath.ToSlash(line))
	}
	sort.Strings(files)
	return files, nil
}
