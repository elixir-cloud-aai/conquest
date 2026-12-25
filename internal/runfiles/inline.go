package runfiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/anuragxxd/conquest/internal/objstore"
	"github.com/anuragxxd/conquest/internal/ownership"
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

// InlineBudgetBytes bounds the bytes all inline answers in flight hold
// together (64 MiB, at least MaxInlineMaxBytes): a request that would
// exceed it answers 503 with Retry-After, so parallel requests can't
// exhaust the server's memory.
const InlineBudgetBytes int64 = 64 << 20

// InlineOwnerShareBytes bounds the bytes one owner's inline answers in
// flight hold (a quarter of InlineBudgetBytes, at least
// MaxInlineMaxBytes), so one caller can't take the whole budget.
const InlineOwnerShareBytes = InlineBudgetBytes / 4

// InlineMaxRequests bounds the inline requests in flight, whatever their
// size: each makes object store calls, so tiny ranges can't flood the
// store (503 above it).
const InlineMaxRequests = 64

// enter counts an inline request in; false if InlineMaxRequests are in
// flight.
func (s *Server) enter() bool {
	s.inlineMu.Lock()
	defer s.inlineMu.Unlock()
	if s.inlineRequests >= s.inlineMaxRequests {
		return false
	}
	s.inlineRequests++
	return true
}

// leave counts an inline request out.
func (s *Server) leave() {
	s.inlineMu.Lock()
	s.inlineRequests--
	s.inlineMu.Unlock()
}

// inlineRetryAfter is the Retry-After (seconds) of a 503 for a full budget.
const inlineRetryAfter = "1"

// reserve takes n bytes of the inline budget for owner; false if they
// don't fit the budget or the owner's share.
func (s *Server) reserve(owner string, n int64) bool {
	s.inlineMu.Lock()
	defer s.inlineMu.Unlock()
	if s.inlineHeld+n > s.inlineBudget || s.inlineByOwner[owner]+n > s.inlineShare {
		return false
	}
	s.inlineHeld += n
	s.inlineByOwner[owner] += n
	return true
}

// release gives owner's n bytes back to the inline budget.
func (s *Server) release(owner string, n int64) {
	s.inlineMu.Lock()
	defer s.inlineMu.Unlock()
	s.inlineHeld -= n
	if s.inlineByOwner[owner] -= n; s.inlineByOwner[owner] <= 0 {
		delete(s.inlineByOwner, owner)
	}
}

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
// true for any other value, several parameters, or a query pair whose key
// or (for inline) value isn't valid percent-encoding, as it might be one.
func inlineMode(r *http.Request) (inline, bad bool) {
	var values []string
	for _, pair := range strings.Split(r.URL.RawQuery, "&") {
		if pair == "" {
			continue
		}
		rawKey, rawValue, _ := strings.Cut(pair, "=")
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			return false, true
		}
		if key != InlineParam {
			continue
		}
		value, err := url.QueryUnescape(rawValue)
		if err != nil {
			return false, true
		}
		values = append(values, value)
	}
	if len(values) == 0 {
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
	if !s.enter() {
		s.log.Warn("run files: too many inline requests at once", "run_id", runID)
		w.Header().Set("Retry-After", inlineRetryAfter)
		writeError(w, http.StatusServiceUnavailable, "too many inline reads at once: retry")
		return
	}
	defer s.leave()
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
	// If-Range: the range only for the same version (strong ETag
	// comparison), else the whole object (RFC 9110, 13.1.5)
	// one Range field and at most one If-Range field, else the whole object
	ranges, ifRanges := r.Header.Values("Range"), r.Header.Values("If-Range")
	if len(ranges) == 1 && len(ifRanges) <= 1 && ifRangeMatches(r.Header.Get("If-Range"), info.ETag) {
		h := ranges[0]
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
		who, _ := ownership.FromContext(ctx)
		if !s.reserve(who.ID, length) {
			s.log.Warn("run files: inline budget used up", "run_id", runID, "length", length)
			w.Header().Set("Retry-After", inlineRetryAfter)
			writeError(w, http.StatusServiceUnavailable, "too many inline reads at once: retry")
			return
		}
		defer s.release(who.ID, length)
		rc, err := reader.GetRange(ctx, bucket, key, start, length, info.ETag)
		if err != nil {
			s.log.Error("run files: read object", "run_id", runID, "key", key, "err", err)
			writeError(w, http.StatusBadGateway, "run storage unavailable")
			return
		}
		body = make([]byte, length)
		_, err = io.ReadFull(rc, body)
		if err == nil {
			// nothing may follow the bytes asked for
			if n, _ := rc.Read(make([]byte, 1)); n != 0 {
				err = fmt.Errorf("more than %d bytes (object changed?)", length)
			}
		} else if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			err = fmt.Errorf("fewer than %d bytes (object changed?): %w", length, err)
		}
		_ = rc.Close()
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
	h.Set("Content-Disposition", contentDisposition(downloadName(runID, rel)))
	h.Set("Accept-Ranges", "bytes")
	if info.ETag != "" {
		h.Set("ETag", `"`+info.ETag+`"`)
	}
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
		// beyond int64: past any object's end, if the range is well formed
		// (a last position beyond int64 too, or none)
		if allDigits(firstStr) && (lastStr == "" || (allDigits(lastStr) && !fits(lastStr))) {
			return 0, 0, true, false
		}
		return 0, 0, false, false
	}
	last := size - 1
	if lastStr != "" {
		l, ok := digits(lastStr)
		if !ok && allDigits(lastStr) { // beyond int64: to the end
			l, ok = size-1, true
			if first > l {
				return 0, 0, true, false
			}
		}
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
	if !allDigits(s) {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// fits reports whether a string of digits fits an int64.
func fits(s string) bool {
	_, ok := digits(s)
	return ok
}

// allDigits reports whether s is a non-empty string of ASCII digits.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ifRangeMatches reports whether a Range applies under the If-Range
// header h: without one, or when h is the object's strong ETag (a weak
// ETag or a date never matches).
func ifRangeMatches(h, etag string) bool {
	h = strings.TrimSpace(h)
	return h == "" || (etag != "" && h == `"`+etag+`"`)
}
