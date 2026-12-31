// Package taskscope decides which objects a TES task may read and write,
// from the inputs and outputs of its stored request:
//
//   - reads: its inputs (exact keys, and keys below DIRECTORY inputs);
//   - writes: its outputs (exact keys, keys below DIRECTORY and wildcard
//     outputs, and Nextflow's control files next to its .exitcode), but
//     never one of its declared FILE inputs, whichever output covers it.
//
// The storage gateway enforces the scope, Conquest's filer stays within it,
// and task creation refuses requests whose outputs name their own inputs
// (Conflict).
package taskscope

import (
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/anuragxxd/conquest/internal/outputglob"
)

// Entry is a TES input or output, as far as its scope depends on it.
type Entry struct {
	URL        string `json:"url"`
	Path       string `json:"path"`
	PathPrefix string `json:"path_prefix"` // outputs only
	Type       string `json:"type"`        // FILE (default) or DIRECTORY
}

func (e Entry) directory() bool { return e.Type == "DIRECTORY" }

func (e Entry) wildcard() bool {
	return e.PathPrefix != "" || strings.ContainsAny(e.Path, "*?[")
}

// Glob reports whether Conquest's filer expands the output's path. It
// uploads any other output from its literal path to its URL.
func (e Entry) Glob() bool {
	return e.PathPrefix != "" && strings.ContainsAny(e.Path, "*?")
}

// Scope is what a task may read and write; objects are "<bucket>/<key>".
type Scope struct {
	inputs                  map[string]bool // FILE inputs, canonical
	readExact, readPrefix   map[string]bool
	writeExact, writePrefix map[string]bool
	controlDir              map[string]bool // "<bucket>/<directory>/"
}

// New returns the scope of a task. Entries without an s3:// URL add nothing.
func New(inputs, outputs []Entry) *Scope {
	s := &Scope{map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}}
	for _, in := range inputs {
		obj, ok := object(in.URL)
		if !ok {
			continue
		}
		if in.directory() {
			s.readPrefix[dirPrefix(obj)] = true
		} else {
			s.readExact[obj] = true
			s.inputs[canonical(obj)] = true
		}
	}
	for _, out := range outputs {
		obj, ok := object(out.URL)
		if !ok {
			continue
		}
		if key, exact := treeObject(obj, out); exact {
			// an exact wildcard: its name, as a file or a directory, as
			// the remote backend grants it
			s.writeExact[key] = true
			s.writePrefix[key+"/"] = true
			continue
		}
		if out.directory() || out.wildcard() {
			s.writePrefix[dirPrefix(obj)] = true
			continue
		}
		s.writeExact[obj] = true
		if _, key, _ := strings.Cut(obj, "/"); strings.Trim(key, "/") != "" {
			// Engines declare outputs as FILE that turn out to be
			// directories (nf-ga4gh releases do for outputs without a
			// type), and Conquest's filer then uploads the files below the
			// output's key. Remote endpoints' entry capabilities don't
			// allow it (internal/backend/remote).
			s.writePrefix[dirPrefix(obj)] = true
		}
		if dir, ok := controlDir(out, obj); ok {
			s.controlDir[dir] = true
		}
	}
	return s
}

// AllowsRead reports whether the task may read bucket/key.
func (s *Scope) AllowsRead(bucket, key string) bool {
	obj := bucket + "/" + key
	return s.readExact[obj] || below(obj, s.readPrefix)
}

// AllowsList reports whether a prefix (ending in "/") lies below one of the
// task's DIRECTORY inputs.
func (s *Scope) AllowsList(bucket, prefix string) bool {
	return below(bucket+"/"+prefix, s.readPrefix)
}

// AllowsWrite reports whether the task may write bucket/key.
func (s *Scope) AllowsWrite(bucket, key string) bool {
	obj := bucket + "/" + key
	if s.inputs[canonical(obj)] {
		return false // an input, whichever output covers it
	}
	if s.writeExact[obj] || below(obj, s.writePrefix) {
		return true
	}
	i := strings.LastIndexByte(obj, '/')
	return s.controlDir[obj[:i+1]] && IsControlFile(obj[i+1:])
}

// IsInput reports whether bucket/key is one of the task's FILE inputs, in
// any spelling (canonical).
func (s *Scope) IsInput(bucket, key string) bool {
	return s.inputs[canonical(bucket+"/"+key)]
}

// Conflict returns an error that names both entries if an output is one of
// the task's own FILE inputs (a FILE output or an exact wildcard with its
// key, in any spelling) or covers one (a DIRECTORY output). It leaves out
// genuine wildcards,
// which engines root at directories that hold inputs (nf-ga4gh: the work
// dir), and outputs below DIRECTORY inputs, where a retried task finds the
// outputs of its earlier attempt; AllowsWrite protects FILE inputs there.
func Conflict(inputs, outputs []Entry) error {
	for i, out := range outputs {
		obj, ok := object(out.URL)
		if !ok {
			continue
		}
		target := canonical(obj)
		covers := func(in string) bool { return in == target }
		if key, exact := treeObject(obj, out); exact {
			target = canonical(key)
		} else if out.Glob() {
			continue
		} else if out.directory() && (out.PathPrefix == "" || !strings.ContainsAny(out.Path, "*?[")) {
			// not brackets either: TES servers expand them, though
			// Conquest's filer doesn't
			covers = func(in string) bool { return strings.HasPrefix(in, dirPrefix(target)) }
		}
		for j, in := range inputs {
			if inObj, ok := object(in.URL); ok && !in.directory() && covers(canonical(inObj)) {
				return fmt.Errorf("output[%d] (%s) would overwrite input[%d] (%s): a task can't write its own inputs", i, out.URL, j, in.URL)
			}
		}
	}
	return nil
}

// Control files: Nextflow keeps a task's .command.* files next to its
// .exitcode and reads some of them back, e.g. .command.env for `env` and
// `eval` outputs. nf-ga4gh doesn't declare all of them.
const (
	// ControlFilesPattern matches the names of the control files a task
	// writes, but not the inputs .command.sh, .command.run (also
	// .command.stage) and .command.in. A list of the letters to accept, not
	// of those to exclude, because glob implementations write negated
	// classes differently ([^x] or [!x]).
	ControlFilesPattern = ".command.[a-hj-qt-z]*"

	exitCodeFile = ".exitcode"
)

// IsControlFile reports whether name is a control file a task may write
// next to its .exitcode without declaring it.
func IsControlFile(name string) bool {
	ok, _ := path.Match(ControlFilesPattern, name)
	return ok
}

// ControlFilesOf returns the directories of a Nextflow task's control
// files, in the task and as a URL, without trailing slashes, if output is
// its .exitcode.
func ControlFilesOf(output Entry) (dir, dirURL string, ok bool) {
	dir, name := path.Split(output.Path)
	dirURL, found := strings.CutSuffix(output.URL, "/"+exitCodeFile)
	if name != exitCodeFile || dir == "" || !found {
		return "", "", false
	}
	return strings.TrimSuffix(dir, "/"), dirURL, true
}

func controlDir(out Entry, obj string) (string, bool) {
	if _, _, ok := ControlFilesOf(out); !ok {
		return "", false
	}
	return strings.TrimSuffix(obj, exitCodeFile), true
}

// ControlFilesOnly returns the pattern to send to a TES server for a
// wildcard output of a Nextflow task whose control files are in dir: a
// pattern for all of them, inputs included, becomes ControlFilesPattern, as
// the server's upload of the inputs would be refused. They are in the work
// directory already.
func ControlFilesOnly(pattern, dir string) string {
	if pattern == dir+"/.command.*" || pattern == dir+"/.command*" {
		return dir + "/" + ControlFilesPattern
	}
	return pattern
}

// HasDotSegment reports whether a key has a "." or ".." segment, also
// between backslashes, which some stores take for slashes. The gateway
// serves no such key, and a filer joining one to a local path would leave
// its directory.
func HasDotSegment(key string) bool {
	for _, part := range strings.FieldsFunc(key, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == "." || part == ".." {
			return true
		}
	}
	return false
}

// treeObject returns the object an exact wildcard output writes
// (outputglob.TreeKey).
func treeObject(obj string, out Entry) (string, bool) {
	bucket, urlKey, _ := strings.Cut(obj, "/")
	key, ok := outputglob.TreeKey(urlKey, out.Path, out.PathPrefix)
	return bucket + "/" + key, ok
}

// object returns "<bucket>/<key>" of an s3:// URL.
func object(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "s3" || u.Host == "" {
		return "", false
	}
	return u.Host + "/" + strings.TrimPrefix(u.Path, "/"), true
}

// canonical returns one spelling for the keys that some S3 stores take for
// the same object: SeaweedFS reads "a//b" and `a\b` as "a/b", SeaweedFS and
// MinIO "/a" as "a". It is for comparing with inputs only: elsewhere, and in
// other stores, these are different objects.
func canonical(obj string) string {
	bucket, key, _ := strings.Cut(obj, "/")
	return bucket + path.Clean("/"+strings.ReplaceAll(key, "\\", "/"))
}

func dirPrefix(obj string) string {
	return strings.TrimRight(obj, "/") + "/"
}

func below(obj string, prefixes map[string]bool) bool {
	for p := range prefixes {
		if strings.HasPrefix(obj, p) {
			return true
		}
	}
	return false
}
