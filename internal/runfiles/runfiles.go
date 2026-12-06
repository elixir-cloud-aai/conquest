// Package runfiles serves a run's logs and outputs to the callers who may
// read the run.
//
// GET /ga4gh/wes/v1/runs/{run_id}/files/{key} answers with a short-lived
// redirect (302) to a URL presigned for exactly that object, in the run's
// own bucket and with the run's credentials; with Accept: application/json
// it answers 200 with that URL and its expiry as JSON instead, for browser
// clients. key is relative to the run's
// root and must lie below its logs/ or outputs/ prefix. The run is read with
// the request's context, so the repository's ownership scope applies: other
// callers' runs, runs whose data was deleted, keys outside those prefixes
// and objects that don't exist all answer 404. Authentication is the
// router's (the route sits with the WES API).
//
// URL turns the s3:// URIs of a run's logs and outputs into these URLs, for
// WES responses.
package runfiles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/ownership"
	"github.com/anuragxxd/conquest/internal/repository/pg"
	"github.com/anuragxxd/conquest/internal/runbucket"
	"github.com/anuragxxd/conquest/internal/storage"
)

// RoutePattern is the chi pattern of the route; wes.FilesRoute mounts it
// (the tests check that both are equal and that runsPrefix and
// filesSegment frame it).
const RoutePattern = "/ga4gh/wes/v1/runs/{run_id}/files/*"

// runsPrefix and filesSegment frame the route's paths.
const (
	runsPrefix   = "/ga4gh/wes/v1/runs/"
	filesSegment = "files"
)

// DefaultExpiry bounds each presigned URL: long enough to follow the
// redirect, short enough that a leaked URL soon stops working.
const DefaultExpiry = 5 * time.Minute

// MaxExpiry caps Config.Expiry: a presigned URL can't be revoked.
const MaxExpiry = time.Hour

// DefaultStorageTimeout bounds the object store calls of one request, so a
// stalled store answers 502 instead of holding the request.
const DefaultStorageTimeout = 30 * time.Second

// prefixes are the top-level directories below a run's root that are
// served.
var prefixes = []string{"logs", "outputs"}

// Runs reads runs; controller.RunController satisfies it. Run must apply
// the context's ownership scope and return pg.ErrNotFound for runs the
// caller may not see.
type Runs interface {
	Run(ctx context.Context, runID string) (*domain.Run, error)
	LayoutOf(run *domain.Run) storage.Layout
}

// Objects gives a run's bucket and clients with the run's credentials:
// Client on the server's S3 endpoint, PresignClient on the endpoint callers
// reach; runbucket.Access satisfies it.
type Objects interface {
	Client(ctx context.Context, runID string) (string, runbucket.Client, error)
	PresignClient(ctx context.Context, runID string) (string, runbucket.Client, error)
}

// Config configures a Server.
type Config struct {
	// BaseURL is this server's public base URL (http(s)://host[/path]), the
	// prefix of the URLs URL gives; empty: URLs are paths on this server.
	BaseURL string
	// Expiry bounds each presigned URL; zero: DefaultExpiry.
	Expiry time.Duration
	// StorageTimeout bounds the object store calls of one request; zero:
	// DefaultStorageTimeout.
	StorageTimeout time.Duration
}

// Server serves runs' files.
type Server struct {
	cfg     Config
	runs    Runs
	objects Objects
	log     *slog.Logger
	now     func() time.Time
}

// New returns a Server.
func New(cfg Config, runs Runs, objects Objects, log *slog.Logger) (*Server, error) {
	if runs == nil || objects == nil {
		return nil, errors.New("run files: runs and objects are required")
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.BaseURL != "" {
		u, err := url.Parse(cfg.BaseURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
			u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return nil, fmt.Errorf("run files: base URL %q: want http(s)://host[/path]", cfg.BaseURL)
		}
	}
	if cfg.Expiry < 0 || cfg.Expiry > MaxExpiry {
		return nil, fmt.Errorf("run files: expiry %s not in 0..%s", cfg.Expiry, MaxExpiry)
	}
	if cfg.Expiry == 0 {
		cfg.Expiry = DefaultExpiry
	}
	if cfg.StorageTimeout <= 0 {
		cfg.StorageTimeout = DefaultStorageTimeout
	}
	if log == nil {
		log = slog.Default()
	}
	return &Server{cfg: cfg, runs: runs, objects: objects, log: log, now: time.Now}, nil
}

// Expiry is how long the presigned URLs the Server redirects to are valid.
func (s *Server) Expiry() time.Duration { return s.cfg.Expiry }

// ServeHTTP answers GET RoutePattern.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	runID, rel, ok := parsePath(r.URL.EscapedPath())
	if !ok || !served(rel) {
		notFound(w)
		return
	}
	// the answer depends on Accept (redirect or JSON)
	w.Header().Add("Vary", "Accept")
	ctx := r.Context()
	// Fail closed: only callers scoped to an owner (authentication on) are
	// served; an unscoped context would see every run.
	if _, scoped := ownership.FromContext(ctx); !scoped {
		notFound(w)
		return
	}
	run, err := s.runs.Run(ctx, runID)
	if errors.Is(err, pg.ErrNotFound) || (err == nil && run == nil) {
		notFound(w)
		return
	}
	if err != nil {
		s.log.Error("run files: read run", "run_id", runID, "err", err)
		writeError(w, http.StatusInternalServerError, "run unreadable")
		return
	}
	if run.DataDeletedAt != nil {
		notFound(w)
		return
	}
	key := s.runs.LayoutOf(run).RunRoot(run.RunID) + rel

	ctx, cancel := context.WithTimeout(ctx, s.cfg.StorageTimeout)
	defer cancel()
	bucket, client, err := s.objects.Client(ctx, run.RunID)
	if err != nil {
		s.log.Error("run files: run storage", "run_id", runID, "err", err)
		writeError(w, http.StatusBadGateway, "run storage unavailable")
		return
	}
	exists, err := client.Exists(ctx, bucket, key)
	if err != nil {
		s.log.Error("run files: stat object", "run_id", runID, "key", key, "err", err)
		writeError(w, http.StatusBadGateway, "run storage unavailable")
		return
	}
	if !exists {
		notFound(w)
		return
	}
	bucket, presigner, err := s.objects.PresignClient(ctx, run.RunID)
	if err != nil {
		s.log.Error("run files: run storage", "run_id", runID, "err", err)
		writeError(w, http.StatusBadGateway, "run storage unavailable")
		return
	}
	// expires_at from before signing: the URL lives at least that long
	// S3 presigned URLs count whole seconds from a whole-second signing
	// time: expires_at, taken before signing in whole seconds, is never
	// later than the URL's own expiry
	expiry := s.cfg.Expiry.Truncate(time.Second)
	expiresAt := s.now().UTC().Truncate(time.Second).Add(expiry)
	target, err := presigner.Presign(ctx, http.MethodGet, bucket, key, expiry)
	if err != nil {
		s.log.Error("run files: presign", "run_id", runID, "key", key, "err", err)
		writeError(w, http.StatusBadGateway, "presign failed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if wantsJSON(r) {
		s.log.Info("run files: presigned URL", "run_id", runID, "key", rel)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(fileLink{target.String(), expiresAt.Format(time.RFC3339)})
		return
	}
	s.log.Info("run files: redirect", "run_id", runID, "key", rel)
	w.Header().Set("Location", target.String())
	w.WriteHeader(http.StatusFound)
}

// fileLink is the JSON answer: the presigned URL and when it expires
// (RFC 3339, UTC).
type fileLink struct {
	URL       string `json:"url"`
	ExpiresAt string `json:"expires_at"`
}

// wantsJSON reports whether the request accepts application/json (with a
// q above 0): browser clients that can't follow the redirect with their
// token (no CORS at S3) get the URL as JSON and navigate to it.
func wantsJSON(r *http.Request) bool {
	for _, header := range r.Header.Values("Accept") {
		for _, part := range splitAccept(header) {
			mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(part))
			if err != nil || mediaType != "application/json" {
				continue
			}
			if q, ok := params["q"]; ok {
				// RFC 9110: q is 0 to 1; NaN, Inf and others don't count
				if v, err := strconv.ParseFloat(q, 64); err != nil || !(v > 0 && v <= 1) {
					continue
				}
			}
			return true
		}
	}
	return false
}

// URL returns the files URL of uri, an s3:// URI of an object below the
// logs/ or outputs/ prefix of run (in layout, the run's), and uri itself for
// anything else: other values, other buckets, prefixes ("…/"), keys the
// route wouldn't serve.
func (s *Server) URL(run *domain.Run, layout storage.Layout, uri string) string {
	if run == nil {
		return uri
	}
	key, ok := strings.CutPrefix(uri, "s3://"+layout.Bucket+"/")
	if !ok {
		return uri
	}
	rel, ok := strings.CutPrefix(key, layout.RunRoot(run.RunID))
	if !ok || !served(rel) {
		return uri
	}
	segments := strings.Split(rel, "/")
	for i, seg := range segments {
		if !validSegment(seg) {
			return uri
		}
		segments[i] = url.PathEscape(seg)
	}
	return s.cfg.BaseURL + runsPrefix + url.PathEscape(run.RunID) + "/" + filesSegment + "/" + strings.Join(segments, "/")
}

// parsePath splits an escaped path /ga4gh/wes/v1/runs/<run>/files/<key...>
// into the run ID and the decoded key. It refuses empty, "." and ".."
// segments, encoded slashes and backslashes, and control characters.
func parsePath(escaped string) (runID, rel string, ok bool) {
	rest, found := strings.CutPrefix(escaped, runsPrefix)
	if !found {
		return "", "", false
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) != 3 || parts[1] != filesSegment {
		return "", "", false
	}
	runID, err := url.PathUnescape(parts[0])
	if err != nil || !validSegment(runID) {
		return "", "", false
	}
	segments := strings.Split(parts[2], "/")
	for i, seg := range segments {
		v, err := url.PathUnescape(seg)
		if err != nil || !validSegment(v) {
			return "", "", false
		}
		segments[i] = v
	}
	return runID, strings.Join(segments, "/"), true
}

// validSegment reports whether a decoded path segment names one directory
// level: not empty, "." or "..", and without slashes, backslashes or
// control characters.
func validSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	if !utf8.ValidString(seg) {
		return false
	}
	for _, c := range seg {
		if c == '/' || c == '\\' || unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// Servable reports whether the route serves rel, a key relative to a run's
// root: below logs/ or outputs/, an object, every segment valid. URL names
// exactly these keys by files URLs.
func Servable(rel string) bool {
	if !served(rel) {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if !validSegment(seg) {
			return false
		}
	}
	return true
}

// served reports whether rel, a key relative to a run's root, lies below
// one of the served prefixes and names an object, not a prefix.
func served(rel string) bool {
	if strings.HasSuffix(rel, "/") {
		return false
	}
	top, rest, ok := strings.Cut(rel, "/")
	if !ok || rest == "" {
		return false
	}
	for _, p := range prefixes {
		if top == p {
			return true
		}
	}
	return false
}

func notFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "not found")
}

// writeError answers as the WES API does (ErrorResponse).
func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Msg        string `json:"msg"`
		StatusCode int    `json:"status_code"`
	}{msg, status})
}

// splitAccept splits an Accept header at commas outside quoted strings.
func splitAccept(header string) []string {
	var parts []string
	start, quoted, escaped := 0, false, false
	for i, c := range header {
		switch {
		case escaped:
			escaped = false
		case quoted && c == '\\':
			escaped = true
		case c == '"':
			quoted = !quoted
		case c == ',' && !quoted:
			parts = append(parts, header[start:i])
			start = i + 1
		}
	}
	return append(parts, header[start:])
}
