// Package storagegw is Conquest's storage gateway: an HTTP front for the
// object store that remote TES endpoints use instead of S3 credentials.
//
// Every task forwarded to a remote endpoint gets capability URLs of the form
//
//	<public URL>/storage/v1/t/<task ID>/<bucket>/<key>?cap=<token>
//
// with the capability in the query, which TES filers already redact from
// their logs and keep when they derive the URLs of files below DIRECTORY and
// wildcard outputs. Each token is bound to one TES input or output entry and
// one direction: an input's token allows GET and HEAD of its object (FILE)
// or of keys below its prefix (DIRECTORY), an output's token allows PUT of
// its object (FILE) or of keys below its prefix (DIRECTORY and wildcard
// outputs), of one object and the keys below it (exact wildcard outputs,
// internal/outputglob), or of keys in one directory with a name prefix
// (Nextflow's control files). A token is
//
//	<key ID>.<grant>.<base64url(object)>.<base64url(HMAC)>
//
// where the grant is "r" or "w", followed by "p" for a prefix, "n" for a
// name prefix or "o" for an object and the keys below it, the object is
// "<bucket>/<key>" (a prefix ends in "/", an "o" object doesn't), and
// the HMAC covers the task ID,
// grant and object. The key ID names the secret that signed it, so the
// secret can rotate while tasks are in flight (Config.PreviousSecret).
//
// A request to such a URL is answered with a 307 redirect to an S3 URL
// presigned at that moment for that one object and method, so nothing
// long-lived leaves Conquest and an URL can't expire while a task waits in a
// remote queue. On top of its token, a request must stay within the task's
// stored TES request:
//
//   - GET and HEAD: the task's inputs (exact keys, and keys below DIRECTORY
//     inputs);
//   - PUT: the task's outputs (exact keys, keys below wildcard and DIRECTORY
//     outputs, the name of an exact wildcard output and the keys below it,
//     and keys in the directory of a FILE output, which is where remote
//     servers upload wildcard renderings of FILE outputs).
//
// Conquest's own task pods get one task-wide token (grant "t", TaskRoot)
// that allows what the stored request allows.
//
// Apart from revoking a refused submission attempt (below), capabilities
// are not revoked one by one; their task's state and age (Config) and its
// run's state decide:
//
//   - URLs work while the task is active and for a grace period after it
//     ends (Grace, default 10 minutes), for uploads racing the end-of-task
//     report;
//   - canceling a task (CANCELING, CANCELED) revokes them at once, without a
//     grace period;
//   - so does canceling the task's run, whatever the task's own state: it may
//     still be waiting for its cancellation, which its endpoint may have
//     refused, or have ended within the grace period;
//   - whatever the task's state, they stop working MaxLifetime after the
//     task was created (default 7 days): the upper bound of a capability's
//     validity, also for a task that never ends at its endpoint;
//   - a presigned URL that a redirect hands out stays valid for
//     PresignExpiry (default 15 minutes, at most an hour) after the
//     redirect, or until the task's maximum lifetime if that comes first,
//     whatever happens to the task meanwhile. S3 checks the expiry when a request
//     starts, and redirects are followed at once, so the expiry only needs
//     to cover the redirect's round trip and the clock skew between Conquest
//     and the store; the default leaves room for skew and slow clients, and
//     operators who keep clocks in sync can lower it.
//
// Entry capabilities are bound to a submission attempt (Grant.Attempt).
// Routing begins an attempt (domain.Task.CapAttempt, a counter in the task
// store) before each candidate's request leaves Conquest, and revokes it
// when the candidate refuses the task (internal/backend/routing); the
// backend that took the task is recorded only for the current attempt. Such
// a token is
//
//	<key ID>.<grant>.<attempt>.<base64url(object)>.<base64url(HMAC)>
//
// with the attempt in decimal (1 or more) and in the HMAC (label v3). It
// works only while its attempt is the task's current one, and, before a
// backend is recorded, only within Config.SubmitWindow after the attempt
// began (default 3 minutes, longer than a submission may take), so that an
// endpoint may stage at once after accepting the task, before Conquest has
// recorded that it did. Tokens without an attempt (four parts) and the
// earlier path URLs work only for tasks that never had an attempt: those
// submitted before attempts were recorded. Conquest's own task pods keep
// their task-wide token whatever the attempt. A request with a token of
// another attempt gets 410.
//
// URLs of the earlier format, with an HMAC of the task ID in the path
// (<public URL>/storage/v1/t/<task ID>/<HMAC>/<bucket>/<key>, task-wide),
// are accepted only with Config.LegacyURLs, for tasks created before the
// format changed.
//
// Two optional extensions serve Conquest's own task pods when they get no S3
// credentials (internal/isolation): SetBound confines every task to a
// prefix, such as its run's root, on top of its request; SetLister lets a
// GET of a prefix URL (key ending in "/") below a DIRECTORY input list the
// keys there. A third, SetRunStorage, serves each task only its run's bucket
// and presigns there with the run's credentials (internal/runbucket), for
// runs with buckets of their own. Without them, the gateway behaves as
// described above.
package storagegw

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/outputglob"
)

// RoutePrefix is the path below which the gateway serves.
const RoutePrefix = "/storage/v1/t"

// TaskLookup reads tasks; repository.TaskStore satisfies it.
type TaskLookup interface {
	Get(ctx context.Context, taskID string) (*domain.Task, error)
}

// RunStates reads the state of a run; repository.RunStore satisfies it. The
// gateway asks once for each request that the task's own state allows.
type RunStates interface {
	GetStatus(ctx context.Context, runID string) (domain.State, error)
}

// Presigner presigns object requests; objstore.S3Client satisfies it.
type Presigner interface {
	Presign(ctx context.Context, method, bucket, key string, expires time.Duration) (*url.URL, error)
}

// MaxListKeys bounds a listing's answer; longer listings get 413.
const MaxListKeys = 100000

// Lister lists the keys below a prefix; objstore.S3Client satisfies it.
type Lister interface {
	ListPrefix(ctx context.Context, bucket, prefix string) ([]string, error)
}

// Bound returns the "<bucket>/<key prefix>" that every object a task reaches
// must lie under, whatever its request names; "" allows nothing.
type Bound func(ctx context.Context, task *domain.Task) (string, error)

// RunStore presigns and lists in one bucket, with that bucket's credentials.
type RunStore interface {
	Presigner
	Lister
}

// RunStorage returns the bucket of a task's run and the store for it.
type RunStorage func(ctx context.Context, task *domain.Task) (bucket string, store RunStore, err error)

// Config configures the gateway.
type Config struct {
	// PublicURL is the gateway's base URL as remote endpoints reach it,
	// e.g. https://conquest.example.org.
	PublicURL string
	// Secret signs capability URLs; at least 32 bytes.
	Secret []byte
	// KeyID names Secret in the tokens it signs (1 to 32 of A-Z, a-z, 0-9,
	// "_" and "-"). Default: derived from Secret, so a new secret gets a new
	// ID.
	KeyID string
	// PreviousSecret, if set, is the secret Secret replaced: tokens it
	// signed (PreviousKeyID) are accepted until PreviousUntil, so tasks in
	// flight keep working while the secret rotates. New tokens always use
	// Secret.
	PreviousSecret []byte
	// PreviousKeyID names PreviousSecret; default derived from it, as for
	// KeyID.
	PreviousKeyID string
	// PreviousUntil ends the overlap; required with PreviousSecret.
	PreviousUntil time.Time
	// LegacyURLs also accepts URLs of the earlier format, with a task-wide
	// HMAC in the path, for tasks created before the format changed.
	LegacyURLs bool
	// Buckets the gateway serves; requests for others are refused. With
	// SetRunStorage, each task's run's bucket replaces them.
	Buckets []string
	// PresignExpiry bounds each redirect's presigned URL (default 15m, at
	// most MaxPresignExpiry).
	PresignExpiry time.Duration
	// Grace is how long after a task ends its URLs keep working
	// (default 10m), for uploads racing the end-of-task report; not for
	// canceled tasks or tasks of canceled runs.
	Grace time.Duration
	// MaxLifetime is how long after a task was created its URLs work at
	// most, whatever its state (default 168h, 7 days).
	MaxLifetime time.Duration
	// SubmitWindow is how long after a submission attempt began its entry
	// URLs work while the task has no recorded backend (default 3m): the
	// longest a submission may take, plus a margin; Conquest derives it from
	// its submission timeout. It lets the endpoint
	// that accepts the task stage before Conquest records the acceptance,
	// and ends a refused attempt whose revocation couldn't be written.
	SubmitWindow time.Duration
}

// Defaults and bounds of the lifetimes in Config.
const (
	DefaultPresignExpiry = 15 * time.Minute
	DefaultGrace         = 10 * time.Minute
	DefaultMaxLifetime   = 7 * 24 * time.Hour
	DefaultSubmitWindow  = 3 * time.Minute
	// MaxPresignExpiry caps PresignExpiry: a redirect is followed at once,
	// so an hour covers any clock skew, and a presigned URL can't be revoked.
	MaxPresignExpiry = time.Hour
	// MinPresignExpiry is the shortest expiry S3 presigned URLs take.
	MinPresignExpiry = time.Second
)

// signingKey is a secret and the ID tokens name it by; until, if set, ends
// its validity.
type signingKey struct {
	id     string
	secret []byte
	until  time.Time
}

// expired reports whether the key's validity has ended at now; it ends at
// until itself.
func (k signingKey) expired(now time.Time) bool {
	return !k.until.IsZero() && !now.Before(k.until)
}

// Gateway signs capability URLs and serves them.
type Gateway struct {
	cfg       Config
	keys      []signingKey // the current key first
	tasks     TaskLookup
	runStates RunStates
	presign   Presigner
	lister    Lister
	bound     Bound
	runs      RunStorage
	log       *slog.Logger
	now       func() time.Time
}

var keyIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// New creates a gateway.
func New(cfg Config, tasks TaskLookup, runStates RunStates, presign Presigner, log *slog.Logger) (*Gateway, error) {
	u, err := url.Parse(cfg.PublicURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("storage gateway public URL %q must be an absolute http(s) URL", cfg.PublicURL)
	}
	if len(cfg.Secret) < 32 {
		return nil, errors.New("storage gateway secret must be at least 32 bytes")
	}
	if len(cfg.Buckets) == 0 {
		return nil, errors.New("storage gateway serves no bucket")
	}
	if runStates == nil {
		return nil, errors.New("storage gateway needs the states of runs")
	}
	keys, err := signingKeys(cfg)
	if err != nil {
		return nil, err
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	switch {
	case cfg.PresignExpiry < 0 || (cfg.PresignExpiry > 0 && cfg.PresignExpiry < MinPresignExpiry) || cfg.PresignExpiry > MaxPresignExpiry:
		return nil, fmt.Errorf("storage gateway presign expiry %s must be 0 (the default) or from %s to %s", cfg.PresignExpiry, MinPresignExpiry, MaxPresignExpiry)
	case cfg.Grace < 0:
		return nil, fmt.Errorf("storage gateway grace period %s must not be negative", cfg.Grace)
	case cfg.MaxLifetime < 0:
		return nil, fmt.Errorf("storage gateway maximum lifetime %s must not be negative", cfg.MaxLifetime)
	case cfg.SubmitWindow < 0:
		return nil, fmt.Errorf("storage gateway submit window %s must not be negative", cfg.SubmitWindow)
	}
	if cfg.PresignExpiry == 0 {
		cfg.PresignExpiry = DefaultPresignExpiry
	}
	if cfg.Grace == 0 {
		cfg.Grace = DefaultGrace
	}
	if cfg.MaxLifetime == 0 {
		cfg.MaxLifetime = DefaultMaxLifetime
	}
	if cfg.SubmitWindow == 0 {
		cfg.SubmitWindow = DefaultSubmitWindow
	}
	if u.Scheme == "http" {
		log.Warn("storage gateway URLs use plain HTTP: capability and presigned URLs can be read on the network; use only on trusted networks")
	}
	if cfg.LegacyURLs {
		log.Warn("storage gateway accepts legacy URLs (capability in the path, task-wide): turn this off once the tasks created before the upgrade have ended")
	}
	return &Gateway{cfg: cfg, keys: keys, tasks: tasks, runStates: runStates, presign: presign, log: log, now: time.Now}, nil
}

// signingKeys checks the keys of cfg and returns them, the current first.
func signingKeys(cfg Config) ([]signingKey, error) {
	current := signingKey{id: cfg.KeyID, secret: cfg.Secret}
	if current.id == "" {
		current.id = deriveKeyID(cfg.Secret)
	}
	if !keyIDPattern.MatchString(current.id) {
		return nil, fmt.Errorf("storage gateway key ID %q must be 1 to 32 of A-Z, a-z, 0-9, _ and -", current.id)
	}
	if len(cfg.PreviousSecret) == 0 {
		if cfg.PreviousKeyID != "" || !cfg.PreviousUntil.IsZero() {
			return nil, errors.New("storage gateway previous key ID and end of overlap need the previous secret")
		}
		return []signingKey{current}, nil
	}
	previous := signingKey{id: cfg.PreviousKeyID, secret: cfg.PreviousSecret, until: cfg.PreviousUntil}
	if previous.id == "" {
		previous.id = deriveKeyID(cfg.PreviousSecret)
	}
	switch {
	case len(cfg.PreviousSecret) < 32:
		return nil, errors.New("storage gateway previous secret must be at least 32 bytes")
	case cfg.PreviousUntil.IsZero():
		return nil, errors.New("storage gateway previous secret needs the end of its overlap")
	case !keyIDPattern.MatchString(previous.id):
		return nil, fmt.Errorf("storage gateway previous key ID %q must be 1 to 32 of A-Z, a-z, 0-9, _ and -", previous.id)
	case previous.id == current.id:
		return nil, fmt.Errorf("storage gateway previous key ID %q is the current key's", previous.id)
	case hmac.Equal(cfg.PreviousSecret, cfg.Secret):
		return nil, errors.New("storage gateway previous secret is the current secret")
	}
	return []signingKey{current, previous}, nil
}

// deriveKeyID names a secret without revealing it: a truncated HMAC of a
// fixed label.
func deriveKeyID(secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("conquest-storage-gateway/key-id"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))[:8]
}

// SetBound confines every task to the prefix bound returns.
func (g *Gateway) SetBound(bound Bound) { g.bound = bound }

// SetLister enables listings: a GET of a prefix URL below one of the task's
// DIRECTORY inputs answers {"keys": [...]} instead of a redirect.
func (g *Gateway) SetLister(l Lister) { g.lister = l }

// SetRunStorage serves each task only its run's bucket, and presigns and
// lists there with the store rs returns (the run's credentials) instead of
// the presigner and lister of New and SetLister. Listings stay off without
// SetLister.
func (g *Gateway) SetRunStorage(rs RunStorage) { g.runs = rs }

// Grants of capability tokens.
const (
	grantRead            = "r"  // GET and HEAD of one object
	grantReadPrefix      = "rp" // GET and HEAD of keys below a prefix
	grantReadNamePrefix  = "rn" // GET and HEAD of keys in a directory with a name prefix
	grantWrite           = "w"  // PUT of one object
	grantWritePrefix     = "wp" // PUT of keys below a prefix
	grantWriteNamePrefix = "wn" // PUT of keys in a directory with a name prefix
	grantReadTree        = "ro" // GET and HEAD of one object and the keys below it
	grantWriteTree       = "wo" // PUT of one object and the keys below it
	grantTask            = "t"  // whatever the task's request allows
)

// Scope is what an entry's capability covers.
type Scope int

const (
	// Object is one object (FILE entries).
	Object Scope = iota
	// Prefix is the keys below a prefix (DIRECTORY and wildcard entries).
	Prefix
	// NamePrefix is the keys in one directory whose names start with a
	// given prefix, e.g. ".command." for Nextflow's control files.
	NamePrefix
	// Tree is one object and the keys below it as a directory ("<key>" and
	// "<key>/..."): an exact wildcard output (internal/outputglob), which
	// may be a file or a directory.
	Tree
)

// Grant is what an entry's capability allows.
type Grant struct {
	// Write allows PUT (outputs); otherwise GET and HEAD (inputs).
	Write bool
	Scope Scope
	// Key is the object, prefix or "<directory>/<name prefix>" the grant
	// covers, in the URL's bucket; empty: the URL's key. Set it when the
	// remote filer reaches the entry below the URL's key, e.g. a FILE
	// output sent as a single-file wildcard on its directory's URL.
	Key string
	// Attempt is the task's submission attempt the URL is minted for
	// (domain.Task.CapAttempt); the URL works only while that attempt is
	// the task's current one. 0: no attempt (the earlier format, for
	// routing without attempt records).
	Attempt int64
}

// EntryURL returns the capability URL of one TES input or output of a task:
// the URL of key, carrying a capability that allows grant only. For Prefix
// and NamePrefix grants and for grants on a Key below the URL's key, the
// remote filer appends the rest of the path to the URL's path.
func (g *Gateway) EntryURL(taskID, bucket, key string, grant Grant) string {
	object := key
	if grant.Key != "" {
		object = grant.Key
	}
	object = bucket + "/" + object
	var name string
	switch grant.Scope {
	case Object:
		name = grantRead
	case Prefix:
		name, object = grantReadPrefix, dirPrefix(object)
	case NamePrefix:
		name = grantReadNamePrefix
	case Tree:
		name = grantReadTree
	default:
		// a programming error: never fall back to another scope
		panic(fmt.Sprintf("storage gateway: unknown scope %d", grant.Scope))
	}
	if grant.Write {
		name = "w" + name[1:]
	}
	segments := strings.Split(key, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	token := g.token(taskID, name, object)
	if grant.Attempt > 0 {
		token = g.attemptToken(taskID, grant.Attempt, name, object)
	} else if grant.Attempt < 0 {
		// a programming error: never fall back to an unbound capability
		panic(fmt.Sprintf("storage gateway: negative attempt %d", grant.Attempt))
	}
	return fmt.Sprintf("%s%s/%s/%s/%s?cap=%s", g.cfg.PublicURL, RoutePrefix, url.PathEscape(taskID),
		url.PathEscape(bucket), strings.Join(segments, "/"), token)
}

// TaskRoot returns the task-wide capability URL of a task on the given base
// URL (e.g. Conquest's in-cluster address), for Conquest's own task pods:
// object URLs are <root path>/<bucket>/<key>?<root query>.
func (g *Gateway) TaskRoot(baseURL, taskID string) string {
	return fmt.Sprintf("%s%s/%s?cap=%s", strings.TrimRight(baseURL, "/"), RoutePrefix,
		url.PathEscape(taskID), g.token(taskID, grantTask, ""))
}

// token signs a grant with the current key.
func (g *Gateway) token(taskID, grant, object string) string {
	k := g.keys[0]
	return k.id + "." + grant + "." + base64.RawURLEncoding.EncodeToString([]byte(object)) + "." +
		base64.RawURLEncoding.EncodeToString(mac(k, taskID, grant, object))
}

// attemptToken signs a grant of one submission attempt with the current
// key: <key ID>.<grant>.<attempt>.<object>.<HMAC>.
func (g *Gateway) attemptToken(taskID string, attempt int64, grant, object string) string {
	k := g.keys[0]
	n := strconv.FormatInt(attempt, 10)
	return k.id + "." + grant + "." + n + "." + base64.RawURLEncoding.EncodeToString([]byte(object)) + "." +
		base64.RawURLEncoding.EncodeToString(macFields(k, "conquest-storage-gateway/v3", taskID, n, grant, object))
}

// mac is the HMAC of a grant; each field is length-prefixed, so no two
// grants share an input.
func mac(k signingKey, taskID, grant, object string) []byte {
	return macFields(k, "conquest-storage-gateway/v2", taskID, grant, object)
}

// macFields is the HMAC of label and the length-prefixed fields; tokens of
// different formats use different labels, so none verifies as another.
func macFields(k signingKey, label string, fields ...string) []byte {
	m := hmac.New(sha256.New, k.secret)
	m.Write([]byte(label))
	for _, field := range fields {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(field)))
		m.Write(n[:])
		m.Write([]byte(field))
	}
	return m.Sum(nil)
}

// capability is a verified grant.
type capability struct {
	grant  string
	object string // "<bucket>/<key>"; a prefix ends in "/"; "" for grantTask
	// attempt is the submission attempt of a five-part token; 0 for tokens
	// of the earlier format.
	attempt int64
	// legacy marks a capability of a legacy path URL (task-wide, but not
	// one of Conquest's own pods).
	legacy bool
}

// verify checks a token for a task; it returns false for malformed,
// unknown, expired and forged tokens alike.
func (g *Gateway) verify(taskID, token string) (capability, bool) {
	parts := strings.Split(token, ".")
	var attempt int64
	switch len(parts) {
	case 4:
	case 5:
		// <key ID>.<grant>.<attempt>.<object>.<HMAC>: the attempt in its
		// canonical decimal form only, from 1
		n, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || n < 1 || strconv.FormatInt(n, 10) != parts[2] || parts[1] == grantTask {
			return capability{}, false
		}
		attempt = n
		parts = append(parts[:2], parts[3:]...)
	default:
		return capability{}, false
	}
	kid, grant := parts[0], parts[1]
	switch grant {
	case grantRead, grantReadPrefix, grantReadNamePrefix, grantReadTree,
		grantWrite, grantWritePrefix, grantWriteNamePrefix, grantWriteTree, grantTask:
	default:
		return capability{}, false
	}
	object, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return capability{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil {
		return capability{}, false
	}
	k, ok := g.key(kid)
	if !ok {
		return capability{}, false
	}
	want := mac(k, taskID, grant, string(object))
	if attempt > 0 {
		want = macFields(k, "conquest-storage-gateway/v3", taskID, strconv.FormatInt(attempt, 10), grant, string(object))
	}
	if !hmac.Equal(sig, want) {
		return capability{}, false
	}
	c := capability{grant: grant, object: string(object), attempt: attempt}
	prefix := grant == grantReadPrefix || grant == grantWritePrefix
	namePrefix := grant == grantReadNamePrefix || grant == grantWriteNamePrefix
	tree := grant == grantReadTree || grant == grantWriteTree
	if (grant == grantTask) != (c.object == "") || (prefix && !strings.HasSuffix(c.object, "/")) ||
		(namePrefix && strings.HasSuffix(c.object, "/")) || (tree && !isTreeObject(c.object)) {
		return capability{}, false // never issued
	}
	return c, true
}

// isTreeObject reports whether object is "<bucket>/<key>" with a key that
// doesn't end in "/", as Tree grants are issued.
func isTreeObject(object string) bool {
	bucket, key, ok := strings.Cut(object, "/")
	return ok && bucket != "" && key != "" && !strings.HasSuffix(key, "/")
}

// key returns the key with the given ID if it is valid now.
func (g *Gateway) key(id string) (signingKey, bool) {
	for _, k := range g.keys {
		if k.id == id {
			if k.expired(g.now()) {
				return signingKey{}, false
			}
			return k, true
		}
	}
	return signingKey{}, false
}

// legacySign is the path signature of the earlier URL format: an HMAC of
// the task ID alone.
func (g *Gateway) legacySign(k signingKey, taskID string) string {
	mac := hmac.New(sha256.New, k.secret)
	mac.Write([]byte("conquest-storage-gateway/v1\x00" + taskID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// verifyLegacy checks a path signature of the earlier format against the
// keys valid now; a match is a task-wide capability.
func (g *Gateway) verifyLegacy(taskID, sig string) (capability, bool) {
	for _, k := range g.keys {
		if k.expired(g.now()) {
			continue
		}
		if hmac.Equal([]byte(sig), []byte(g.legacySign(k, taskID))) {
			return capability{grant: grantTask, legacy: true}, true
		}
	}
	return capability{}, false
}

// allows reports whether the capability covers method on bucket/key.
func (c capability) allows(method, bucket, key string) bool {
	if c.grant == grantTask {
		return true // the task's request decides
	}
	if strings.HasPrefix(c.grant, "w") != (method == http.MethodPut) {
		return false
	}
	obj := bucket + "/" + key
	switch c.grant {
	case grantRead, grantWrite:
		return obj == c.object
	case grantReadNamePrefix, grantWriteNamePrefix:
		rest, ok := strings.CutPrefix(obj, c.object)
		return ok && rest != "" && !strings.Contains(rest, "/")
	case grantReadTree, grantWriteTree:
		rest, ok := strings.CutPrefix(obj, c.object+"/")
		return obj == c.object || (ok && rest != "")
	}
	return len(obj) > len(c.object) && strings.HasPrefix(obj, c.object)
}

// Routes mounts the gateway.
func (g *Gateway) Routes(r chi.Router) {
	r.MethodFunc(http.MethodGet, RoutePrefix+"/*", g.serve)
	r.MethodFunc(http.MethodHead, RoutePrefix+"/*", g.serve)
	r.MethodFunc(http.MethodPut, RoutePrefix+"/*", g.serve)
}

func (g *Gateway) serve(w http.ResponseWriter, r *http.Request) {
	taskID, bucket, key, capab, status := g.authorize(r)
	if status != 0 {
		if status == http.StatusBadRequest {
			http.Error(w, "malformed storage URL", status)
		} else {
			// same answer as for a missing task: don't confirm task IDs
			http.Error(w, "not found", status)
		}
		return
	}
	task, err := g.tasks.Get(r.Context(), taskID)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if !g.active(task) {
		http.Error(w, "task has ended", http.StatusGone)
		return
	}
	if !g.currentAttempt(task, capab) {
		g.log.Warn("storage gateway: capability of another submission attempt", "task_id", taskID,
			"attempt", capab.attempt, "current_attempt", task.CapAttempt, "method", r.Method)
		http.Error(w, "capability of another submission attempt", http.StatusGone)
		return
	}
	if !g.runOpen(w, r, task) {
		return
	}
	presign, lister, ok := g.storeFor(w, r, task, bucket)
	if !ok {
		return
	}
	if !g.withinBound(r.Context(), task, bucket, key) {
		g.log.Warn("storage gateway: out of bound", "task_id", taskID, "method", r.Method, "bucket", bucket, "key", key)
		http.Error(w, "object outside the task's bound", http.StatusForbidden)
		return
	}
	if !capab.allows(r.Method, bucket, key) {
		g.log.Warn("storage gateway: outside the capability", "task_id", taskID, "method", r.Method, "bucket", bucket, "key", key)
		http.Error(w, "object not covered by this capability", http.StatusForbidden)
		return
	}
	scope, err := scopeOf(task)
	if err != nil {
		g.log.Error("storage gateway: unreadable task request", "task_id", taskID, "err", err)
		http.Error(w, "task request unreadable", http.StatusInternalServerError)
		return
	}
	if lister != nil && r.Method == http.MethodGet && strings.HasSuffix(key, "/") {
		g.list(w, r, lister, taskID, scope, bucket, key)
		return
	}
	write := r.Method == http.MethodPut
	if !scope.allows(bucket, key, write) {
		g.log.Warn("storage gateway: out of scope", "task_id", taskID, "method", r.Method, "bucket", bucket, "key", key)
		http.Error(w, "object not in the task's inputs or outputs", http.StatusForbidden)
		return
	}
	expiry, ok := g.presignExpiry(task)
	if !ok {
		http.Error(w, "task has ended", http.StatusGone)
		return
	}
	target, err := presign.Presign(r.Context(), r.Method, bucket, key, expiry)
	if err != nil {
		g.log.Error("storage gateway: presign failed", "task_id", taskID, "err", err)
		http.Error(w, "presign failed", http.StatusBadGateway)
		return
	}
	g.log.Info("storage gateway: redirect", "task_id", taskID, "method", r.Method, "bucket", bucket, "key", key)
	// 307 keeps the method and body (RFC 9110 §15.4.8).
	w.Header().Set("Location", target.String())
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusTemporaryRedirect)
}

// runOpen checks that the task's run wasn't canceled; otherwise, or if its
// state can't be read, it answers the request. It decides by the run's state
// because its tasks reach CANCELED later, one by one, or not at all if their
// backend's cancel fails.
func (g *Gateway) runOpen(w http.ResponseWriter, r *http.Request, task *domain.Task) bool {
	if task.RunID == "" {
		return true
	}
	state, err := g.runStates.GetStatus(r.Context(), task.RunID)
	if err != nil {
		g.log.Error("storage gateway: run state unavailable", "task_id", task.TaskID, "run_id", task.RunID, "err", err)
		http.Error(w, "run state unavailable", http.StatusBadGateway)
		return false
	}
	if state == domain.StateCanceling || state == domain.StateCanceled {
		g.log.Info("storage gateway: run was canceled", "task_id", task.TaskID, "run_id", task.RunID, "method", r.Method)
		http.Error(w, "run was canceled", http.StatusGone)
		return false
	}
	return true
}

// storeFor checks that the task may use bucket and returns the presigner and
// lister (nil: no listings) for it; otherwise it answers the request.
func (g *Gateway) storeFor(w http.ResponseWriter, r *http.Request, task *domain.Task, bucket string) (Presigner, Lister, bool) {
	if g.runs == nil {
		if !contains(g.cfg.Buckets, bucket) {
			http.Error(w, "bucket not served", http.StatusForbidden)
			return nil, nil, false
		}
		return g.presign, g.lister, true
	}
	runBucket, store, err := g.runs(r.Context(), task)
	if err != nil {
		g.log.Error("storage gateway: run storage failed", "task_id", task.TaskID, "err", err)
		http.Error(w, "run storage unavailable", http.StatusBadGateway)
		return nil, nil, false
	}
	if runBucket == "" || bucket != runBucket {
		g.log.Warn("storage gateway: not the run's bucket", "task_id", task.TaskID, "bucket", bucket)
		http.Error(w, "bucket not served", http.StatusForbidden)
		return nil, nil, false
	}
	var lister Lister
	if g.lister != nil {
		lister = store
	}
	return store, lister, true
}

// withinBound reports whether bucket/key lies under the task's bound; with
// no bound set, everything does.
func (g *Gateway) withinBound(ctx context.Context, task *domain.Task, bucket, key string) bool {
	if g.bound == nil {
		return true
	}
	prefix, err := g.bound(ctx, task)
	if err != nil {
		g.log.Error("storage gateway: bound failed", "task_id", task.TaskID, "err", err)
		return false
	}
	return prefix != "" && strings.HasPrefix(bucket+"/"+key, prefix)
}

// list answers the keys below prefix, which must lie below a DIRECTORY input.
func (g *Gateway) list(w http.ResponseWriter, r *http.Request, lister Lister, taskID string, s *scope, bucket, prefix string) {
	if !s.allowsList(bucket, prefix) {
		g.log.Warn("storage gateway: listing out of scope", "task_id", taskID, "bucket", bucket, "prefix", prefix)
		http.Error(w, "prefix not below the task's directory inputs", http.StatusForbidden)
		return
	}
	keys, err := lister.ListPrefix(r.Context(), bucket, prefix)
	if err != nil {
		g.log.Error("storage gateway: listing failed", "task_id", taskID, "err", err)
		http.Error(w, "listing failed", http.StatusBadGateway)
		return
	}
	// Keys with "." or ".." segments can't be served (parsePath refuses
	// them), and a filer joining them to a local path would leave its
	// directory: leave them out.
	listed := keys[:0]
	for _, k := range keys {
		if hasDotSegment(k) {
			g.log.Warn("storage gateway: listing skips key with dot segments", "task_id", taskID, "bucket", bucket, "key", k)
			continue
		}
		listed = append(listed, k)
	}
	keys = listed
	if len(keys) > MaxListKeys {
		g.log.Warn("storage gateway: listing too long", "task_id", taskID, "bucket", bucket, "prefix", prefix, "keys", len(keys))
		http.Error(w, fmt.Sprintf("more than %d keys", MaxListKeys), http.StatusRequestEntityTooLarge)
		return
	}
	if keys == nil {
		keys = []string{}
	}
	g.log.Info("storage gateway: list", "task_id", taskID, "bucket", bucket, "prefix", prefix, "keys", len(keys))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		Keys []string `json:"keys"`
	}{keys})
}

// presignExpiry is the expiry of a presigned URL for task, read when it is
// presigned: PresignExpiry, but no longer than what remains of the task's
// maximum lifetime, in whole seconds (the unit of S3 expiries), so a
// presigned URL doesn't outlive it. With less than a second left, ok is
// false and nothing may be presigned.
func (g *Gateway) presignExpiry(task *domain.Task) (expiry time.Duration, ok bool) {
	remaining := task.CreatedAt.Add(g.cfg.MaxLifetime).Sub(g.now())
	if remaining >= g.cfg.PresignExpiry {
		return g.cfg.PresignExpiry, true
	}
	if remaining < MinPresignExpiry {
		return 0, false
	}
	return remaining.Truncate(time.Second), true
}

// currentAttempt reports whether a capability belongs to the task's current
// submission attempt:
//
//   - the task-wide capability of Conquest's own pods (TaskRoot) always does:
//     the local backend adopts a Job an earlier attempt created, with that
//     attempt's capability, and it never leaves Conquest's pods;
//   - capabilities without an attempt (the earlier format, legacy path URLs)
//     do only for tasks that never had an attempt, i.e. dispatched before
//     attempts were recorded;
//   - a capability of an attempt does if that attempt is the task's current
//     one, and, while no backend is recorded for the task, began at most
//     SubmitWindow ago (by the task store's clock).
func (g *Gateway) currentAttempt(task *domain.Task, c capability) bool {
	switch {
	case c.grant == grantTask && !c.legacy:
		return true
	case c.attempt == 0:
		return task.CapAttempt == 0
	case c.attempt != task.CapAttempt:
		return false
	case task.BackendRef != "":
		return true
	}
	return task.CapAttemptAge != nil && *task.CapAttemptAge < g.cfg.SubmitWindow
}

// active reports whether a task's capabilities work now: within its
// maximum lifetime, and while it is active or within the grace period after
// it ended, unless it was canceled.
func (g *Gateway) active(task *domain.Task) bool {
	now := g.now()
	if task.CreatedAt.IsZero() || !now.Before(task.CreatedAt.Add(g.cfg.MaxLifetime)) {
		return false // no creation time: the cap can't be checked
	}
	switch {
	case task.State == domain.StateCanceling || task.State == domain.StateCanceled:
		return false
	case !task.State.IsTerminal():
		return true
	}
	// every other end, terminal states added later included, keeps the
	// grace period
	end := task.UpdatedAt
	if task.FinishedAt != nil {
		end = *task.FinishedAt
	}
	return now.Sub(end) <= g.cfg.Grace
}

// authorize parses the request's URL and checks its capability: the query's
// cap parameter, or, with LegacyURLs and no cap parameter, a path signature
// of the earlier format. A non-zero status refuses the request.
func (g *Gateway) authorize(r *http.Request) (taskID, bucket, key string, c capability, status int) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", "", "", capability{}, http.StatusNotFound
	}
	caps, hasCap := query["cap"]
	if !hasCap {
		if !g.cfg.LegacyURLs {
			return "", "", "", capability{}, http.StatusNotFound
		}
		parts, ok := parsePath(r.URL.EscapedPath(), 3)
		if !ok {
			return "", "", "", capability{}, http.StatusBadRequest
		}
		c, ok := g.verifyLegacy(parts[0], parts[1])
		if !ok {
			return "", "", "", capability{}, http.StatusNotFound
		}
		return parts[0], parts[2], parts[3], c, 0
	}
	if len(caps) != 1 {
		return "", "", "", capability{}, http.StatusNotFound
	}
	parts, ok := parsePath(r.URL.EscapedPath(), 2)
	if !ok {
		return "", "", "", capability{}, http.StatusBadRequest
	}
	c, ok = g.verify(parts[0], caps[0])
	if !ok {
		return "", "", "", capability{}, http.StatusNotFound
	}
	return parts[0], parts[1], parts[2], c, 0
}

// parsePath splits /storage/v1/t/<n segments>/<key...>, e.g. task and
// bucket (n = 2), and decodes them; key segments with "." or ".." are
// refused.
func parsePath(escaped string, n int) ([]string, bool) {
	rest, found := strings.CutPrefix(escaped, RoutePrefix+"/")
	if !found {
		return nil, false
	}
	parts := strings.SplitN(rest, "/", n+1)
	if len(parts) != n+1 || parts[n] == "" {
		return nil, false
	}
	decoded := make([]string, 0, n+1)
	for _, p := range parts[:n] {
		v, err := url.PathUnescape(p)
		if err != nil || v == "" {
			return nil, false
		}
		decoded = append(decoded, v)
	}
	var keyParts []string
	for _, seg := range strings.Split(parts[n], "/") {
		v, err := url.PathUnescape(seg)
		if err != nil || hasDotSegment(v) {
			return nil, false
		}
		keyParts = append(keyParts, v)
	}
	return append(decoded, strings.Join(keyParts, "/")), true
}

// hasDotSegment reports whether a decoded path segment is, or contains as
// an encoded slash (%2F) would, a "." or ".." segment.
func hasDotSegment(decoded string) bool {
	for _, part := range strings.Split(decoded, "/") {
		if part == "." || part == ".." {
			return true
		}
	}
	return false
}

// scope is what a task may read and write.
type scope struct {
	readExact, readPrefix   map[string]bool // "bucket/key"
	writeExact, writePrefix map[string]bool
}

func scopeOf(task *domain.Task) (*scope, error) {
	var req struct {
		Inputs []struct {
			URL  string `json:"url"`
			Type string `json:"type"`
		} `json:"inputs"`
		Outputs []struct {
			URL        string `json:"url"`
			Path       string `json:"path"`
			PathPrefix string `json:"path_prefix"`
			Type       string `json:"type"`
		} `json:"outputs"`
	}
	if err := json.Unmarshal(task.TaskRequestPayload, &req); err != nil {
		return nil, err
	}
	s := &scope{map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}}
	for _, in := range req.Inputs {
		obj, ok := s3Object(in.URL)
		if !ok {
			continue
		}
		if in.Type == "DIRECTORY" {
			s.readPrefix[dirPrefix(obj)] = true
		} else {
			s.readExact[obj] = true
		}
	}
	for _, out := range req.Outputs {
		obj, ok := s3Object(out.URL)
		if !ok {
			continue
		}
		wildcard := out.PathPrefix != "" || strings.ContainsAny(out.Path, "*?[")
		bucket, urlKey, _ := strings.Cut(obj, "/")
		if key, exact := outputglob.TreeKey(urlKey, out.Path, out.PathPrefix); exact {
			// an exact wildcard: its name, as a file or a directory, as
			// the remote backend grants it
			s.writeExact[bucket+"/"+key] = true
			s.writePrefix[bucket+"/"+key+"/"] = true
			continue
		}
		if out.Type == "DIRECTORY" || wildcard {
			s.writePrefix[dirPrefix(obj)] = true
			continue
		}
		s.writeExact[obj] = true
		if dir := path.Dir(obj); dir != "." {
			s.writePrefix[dir+"/"] = true
		}
	}
	return s, nil
}

func (s *scope) allows(bucket, key string, write bool) bool {
	obj := bucket + "/" + key
	exact, prefixes := s.readExact, s.readPrefix
	if write {
		exact, prefixes = s.writeExact, s.writePrefix
	}
	if exact[obj] {
		return true
	}
	for p := range prefixes {
		if strings.HasPrefix(obj, p) {
			return true
		}
	}
	return false
}

// allowsList reports whether a prefix (ending in "/") lies below one of the
// task's DIRECTORY inputs.
func (s *scope) allowsList(bucket, prefix string) bool {
	obj := bucket + "/" + prefix
	for p := range s.readPrefix {
		if strings.HasPrefix(obj, p) {
			return true
		}
	}
	return false
}

func s3Object(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "s3" || u.Host == "" {
		return "", false
	}
	key := strings.TrimPrefix(u.Path, "/")
	if key == "" {
		return u.Host + "/", true
	}
	return u.Host + "/" + key, true
}

func dirPrefix(obj string) string {
	return strings.TrimRight(obj, "/") + "/"
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
