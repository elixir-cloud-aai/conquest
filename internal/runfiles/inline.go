package runfiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/anuragxxd/conquest/internal/objstore"
	"github.com/anuragxxd/conquest/internal/runbucket"
)

// InlineParam is the query parameter that selects the inline mode
// (?inline=1 or ?inline=true): the server reads the object and answers with
// its bytes, for browser clients that can't read presigned URLs (no CORS at
// the object store).
const InlineParam = "inline"

// DefaultInlineMaxBytes is the default of Config.InlineMaxBytes (2 MiB).
const DefaultInlineMaxBytes int64 = 2 << 20

// MaxInlineMaxBytes caps Config.InlineMaxBytes (16 MiB): the server holds
// each inline answer in memory before it sends it.
const MaxInlineMaxBytes int64 = 16 << 20

// ObjectReader reads objects for the inline mode; objstore.S3Client
// satisfies it. A Client without it answers inline requests with 502.
type ObjectReader interface {
	// Stat returns the object's size and ETag, or an error wrapping
	// objstore.ErrObjectNotFound if it doesn't exist.
	Stat(ctx context.Context, bucket, key string) (objstore.ObjectInfo, error)
	// GetRange reads length bytes of the object from offset, only while
	// its ETag is etag (if not empty).
	GetRange(ctx context.Context, bucket, key string, offset, length int64, etag string) (io.ReadCloser, error)
}

// inlineMode reports whether the request selects the inline mode: one
// inline parameter, "1" or "true" (inline), "0" or "false" (not); bad is
// true for any other value or several parameters.
func inlineMode(r *http.Request) (inline, bad bool) {
	values, ok := r.URL.Query()[InlineParam]
	if !ok {
		return false, false
	}
	if len(values) != 1 {
		return false, true
	}
	switch values[0] {
	case "1", "true":
		return true, false
	case "0", "false":
		return false, false
	}
	return false, true
}

// serveInline answers with the bytes of the object key (rel relative to
// the run's root), or of one byte range of it, up to the configured cap.
// It reads them in full before it answers, so a store error answers 502
// without sending any of the object.
func (s *Server) serveInline(ctx context.Context, w http.ResponseWriter, r *http.Request, client runbucket.Client, bucket, key, runID, rel string) {
	w.Header().Set("Cache-Control", "no-store")
	reader, ok := client.(ObjectReader)
	if !ok {
		s.log.Error("run files: the object store client can't read objects inline", "run_id", runID)
		writeError(w, http.StatusBadGateway, "run storage unavailable")
		return
	}
	info, err := reader.Stat(ctx, bucket, key)
	if errors.Is(err, objstore.ErrObjectNotFound) {
		notFound(w)
		return
	}
	if err != nil {
		s.log.Error("run files: stat object", "run_id", runID, "key", key, "err", err)
		writeError(w, http.StatusBadGateway, "run storage unavailable")
		return
	}
	size := info.Size
	start, length, status := int64(0), size, http.StatusOK
	// If-Range: the server keeps no validators to compare, so it sends the
	// whole object (RFC 9110, 13.1.5)
	if h := r.Header.Get("Range"); h != "" && r.Header.Get("If-Range") == "" {
		first, n, ranged, satisfiable := parseRange(h, size)
		if ranged && !satisfiable {
			w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
			writeError(w, http.StatusRequestedRangeNotSatisfiable, "range not satisfiable")
			return
		}
		if ranged {
			start, length, status = first, n, http.StatusPartialContent
		}
	}
	if length > s.cfg.InlineMaxBytes {
		writeError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("more than %d bytes: request a range or the presigned URL", s.cfg.InlineMaxBytes))
		return
	}
	var body []byte
	if length > 0 {
		rc, err := reader.GetRange(ctx, bucket, key, start, length, info.ETag)
		if err != nil {
			s.log.Error("run files: read object", "run_id", runID, "key", key, "err", err)
			writeError(w, http.StatusBadGateway, "run storage unavailable")
			return
		}
		body, err = io.ReadAll(io.LimitReader(rc, length+1))
		_ = rc.Close()
		if err == nil && int64(len(body)) != length {
			err = fmt.Errorf("read %d bytes, want %d (object changed?)", len(body), length)
		}
		if err != nil {
			s.log.Error("run files: read object", "run_id", runID, "key", key, "err", err)
			writeError(w, http.StatusBadGateway, "run storage unavailable")
			return
		}
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Content-Disposition", contentDisposition(path.Base(rel)))
	h.Set("Accept-Ranges", "bytes")
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	if status == http.StatusPartialContent {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, size))
	}
	s.log.Info("run files: inline", "run_id", runID, "key", rel, "offset", start, "length", length)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// parseRange reads a Range header for an object of size bytes. ranged is
// false if the server sends the whole object instead, as RFC 9110 lets it
// for headers it doesn't support: other units, several ranges, malformed
// ones. Otherwise satisfiable tells whether the one range overlaps the
// object (else 416), and start and length give the bytes it selects.
func parseRange(header string, size int64) (start, length int64, ranged, satisfiable bool) {
	unit, spec, ok := strings.Cut(strings.TrimSpace(header), "=")
	if !ok || !strings.EqualFold(strings.TrimSpace(unit), "bytes") || strings.Contains(spec, ",") {
		return 0, 0, false, false
	}
	firstStr, lastStr, ok := strings.Cut(strings.TrimSpace(spec), "-")
	if !ok {
		return 0, 0, false, false
	}
	if firstStr == "" { // suffix range: the last n bytes
		n, ok := digits(lastStr)
		if !ok {
			return 0, 0, false, false
		}
		if n == 0 || size == 0 {
			return 0, 0, true, false
		}
		n = min(n, size)
		return size - n, n, true, true
	}
	first, ok := digits(firstStr)
	if !ok {
		return 0, 0, false, false
	}
	last := size - 1
	if lastStr != "" {
		l, ok := digits(lastStr)
		if !ok || l < first {
			return 0, 0, false, false
		}
		last = min(l, size-1)
	}
	if first >= size {
		return 0, 0, true, false
	}
	return first, last - first + 1, true, true
}

// digits parses a non-empty string of ASCII digits that fits an int64.
func digits(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}
