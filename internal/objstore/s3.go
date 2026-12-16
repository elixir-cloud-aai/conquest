package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Client implements Client using the MinIO Go SDK (S3-compatible).
type S3Client struct {
	mc *minio.Client
}

// S3Config holds the config for connecting to an S3-compatible store.
type S3Config struct {
	Endpoint  string // e.g. "minio.platform.svc.cluster.local:9000"
	AccessKey string
	SecretKey string
	Region    string
	UseSSL    bool
}

// NewS3Client creates a new S3-compatible object store client.
func NewS3Client(cfg S3Config) (*S3Client, error) {
	mc, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: cfg.UseSSL,
		Region: cfg.Region,
	})
	if err != nil {
		return nil, err
	}
	return &S3Client{mc: mc}, nil
}

func (c *S3Client) Get(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	obj, err := c.mc.GetObject(ctx, bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	return obj, nil
}

func (c *S3Client) Put(ctx context.Context, bucket, key string, r io.Reader, size int64) error {
	opts := minio.PutObjectOptions{}
	if size < 0 {
		size = -1 // minio interprets -1 as unknown size
	}
	_, err := c.mc.PutObject(ctx, bucket, key, r, size, opts)
	return err
}

func (c *S3Client) Delete(ctx context.Context, bucket, key string) error {
	return c.mc.RemoveObject(ctx, bucket, key, minio.RemoveObjectOptions{})
}

func (c *S3Client) Exists(ctx context.Context, bucket, key string) (bool, error) {
	_, err := c.Stat(ctx, bucket, key)
	if errors.Is(err, ErrObjectNotFound) {
		return false, nil
	}
	return err == nil, err
}

// ObjectInfo describes a stored object.
type ObjectInfo struct {
	// Size is the object's length in bytes.
	Size int64
	// ETag is the store's entity tag of the object, without quotes.
	ETag string
}

// ErrObjectNotFound is wrapped by the errors of Stat for objects that don't
// exist.
var ErrObjectNotFound = errors.New("object not found")

// Stat returns the size and ETag of an object; for an object that doesn't
// exist, an error wrapping ErrObjectNotFound.
func (c *S3Client) Stat(ctx context.Context, bucket, key string) (ObjectInfo, error) {
	info, err := c.mc.StatObject(ctx, bucket, key, minio.StatObjectOptions{})
	if err != nil {
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return ObjectInfo{}, fmt.Errorf("stat %s: %w", key, ErrObjectNotFound)
		}
		return ObjectInfo{}, err
	}
	return ObjectInfo{Size: info.Size, ETag: info.ETag}, nil
}

// GetRange reads length bytes (above 0) of an object from offset, and only
// while the object's ETag is etag, if etag is not empty: a changed object
// fails the read instead of mixing two versions. Errors may also come from
// the reader's Read. Caller must close the reader.
func (c *S3Client) GetRange(ctx context.Context, bucket, key string, offset, length int64, etag string) (io.ReadCloser, error) {
	if offset < 0 || length <= 0 {
		return nil, fmt.Errorf("get range %s: offset %d, length %d: want offset >= 0, length > 0", key, offset, length)
	}
	opts := minio.GetObjectOptions{}
	if err := opts.SetRange(offset, offset+length-1); err != nil {
		return nil, err
	}
	if etag != "" {
		if err := opts.SetMatchETag(etag); err != nil {
			return nil, err
		}
	}
	return c.mc.GetObject(ctx, bucket, key, opts)
}

func (c *S3Client) ListPrefix(ctx context.Context, bucket, prefix string) ([]string, error) {
	var keys []string
	for obj := range c.mc.ListObjects(ctx, bucket, minio.ListObjectsOptions{
		Prefix:    prefix,
		Recursive: true,
	}) {
		if obj.Err != nil {
			return nil, obj.Err
		}
		keys = append(keys, obj.Key)
	}
	return keys, nil
}

// maxPageKeys is the largest page S3 lists (max-keys).
const maxPageKeys = 1000

// scanFactor bounds how many keys ListPrefixMax reads, skipped ones
// included: this many times the limit.
const scanFactor = 10

// ListPrefixMax returns at most limit keys matching a prefix, in key order
// (as S3 lists them), and stops listing there; more reports whether keys
// were left out. Keys that skip accepts (nil: none) are neither returned
// nor counted, but listing also stops after scanFactor*limit keys in all.
func (c *S3Client) ListPrefixMax(ctx context.Context, bucket, prefix string, limit int, skip func(key string) bool) (keys []string, more bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// pages of limit+1 keys, but never above S3's maximum page size
	pageSize := min(limit+1, maxPageKeys)
	scanned := 0
	for obj := range c.mc.ListObjects(ctx, bucket, minio.ListObjectsOptions{
		Prefix:    prefix,
		Recursive: true,
		MaxKeys:   pageSize,
	}) {
		if obj.Err != nil {
			return nil, false, obj.Err
		}
		if scanned == scanFactor*limit {
			return keys, true, nil
		}
		scanned++
		if skip != nil && skip(obj.Key) {
			continue
		}
		if len(keys) == limit {
			return keys, true, nil
		}
		keys = append(keys, obj.Key)
	}
	return keys, false, nil
}

// DeletePrefix deletes every object whose key starts with prefix, in
// batches (S3 DeleteObjects) as it lists them. Nothing to delete is no
// error. It refuses an empty prefix, which would empty the bucket.
func (c *S3Client) DeletePrefix(ctx context.Context, bucket, prefix string) error {
	if prefix == "" {
		return errors.New("delete prefix: empty prefix")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	listErr := make(chan error, 1)
	toDelete := make(chan minio.ObjectInfo)
	go func() {
		defer close(toDelete)
		for obj := range c.mc.ListObjects(ctx, bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
			if obj.Err != nil {
				listErr <- obj.Err
				return
			}
			select {
			case toDelete <- obj:
			case <-ctx.Done():
				return
			}
		}
	}()
	var firstErr error
	for res := range c.mc.RemoveObjects(ctx, bucket, toDelete, minio.RemoveObjectsOptions{}) {
		if firstErr == nil && res.Err != nil {
			firstErr = fmt.Errorf("delete prefix: delete %s: %w", res.ObjectName, res.Err)
			cancel() // stop listing; the rest goes next time
		}
	}
	// RemoveObjects returns once toDelete is closed or ctx is done; a list
	// error is sent before toDelete is closed.
	select {
	case err := <-listErr:
		if firstErr == nil {
			firstErr = fmt.Errorf("delete prefix: list %s: %w", prefix, err)
		}
	default:
	}
	if firstErr == nil {
		if err := ctx.Err(); err != nil {
			firstErr = fmt.Errorf("delete prefix: %w", err)
		}
	}
	return firstErr
}

// Presign returns a URL that performs method (GET, HEAD or PUT) on the
// object without credentials until it expires. The URL names the endpoint
// this client was created with, so create the client with the address the
// URL's users can reach.
func (c *S3Client) Presign(ctx context.Context, method, bucket, key string, expires time.Duration) (*url.URL, error) {
	return c.mc.Presign(ctx, method, bucket, key, expires, nil)
}

// PresignGet returns a URL that GETs the object without credentials until
// it expires, like Presign. params (S3's response-content-disposition,
// response-content-type, ...) are signed into the URL, so the store
// answers with those response headers and nobody can drop them.
func (c *S3Client) PresignGet(ctx context.Context, bucket, key string, expires time.Duration, params url.Values) (*url.URL, error) {
	return c.mc.PresignedGetObject(ctx, bucket, key, expires, params)
}
