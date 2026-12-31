package remote

import (
	"net/url"
	"path"
	"strings"

	"github.com/anuragxxd/conquest/internal/outputglob"
	"github.com/anuragxxd/conquest/internal/taskscope"
)

// Wildcard outputs (TES 1.1) leave the glob syntax to each implementation.
// Engines write their own: Nextflow's has brace alternatives such as
// `*{1,2}.fq.gz`, which Go's path.Match (Funnel) and Python's fnmatch
// don't have, so such outputs silently match nothing.

// rewriteOutputs expands brace alternatives in wildcard outputs, adds
// Nextflow's undeclared control files (TES 1.1 endpoints), takes the task's
// inputs out of declared patterns for them, and, if the
// endpoint is configured for it, sends FILE outputs as single-file
// wildcards (see EndpointConfig.OptionalFileOutputs). It returns, by index
// in the new outputs, the grants of outputs whose URL names more than they
// may write: a FILE output sent as a wildcard on its directory may write
// only its object, an exact wildcard (internal/outputglob) only its name as
// a file or a directory, the control files only ".command.*" in their
// directory (the gateway narrows that to taskscope.ControlFilesPattern).
func rewriteOutputs(task map[string]any, cfg *EndpointConfig) map[int]Grant {
	items, ok := task["outputs"].([]any)
	if !ok {
		return nil
	}
	control, controlDir := -1, ""
	if cfg.TESVersion == TES11 {
		if extra := controlFilesOutput(items); extra != nil {
			control = len(items)
			controlDir, _ = extra["path_prefix"].(string)
			items = append(items, extra)
		}
	}
	grants := map[int]Grant{}
	var out []any
	for i, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			out = append(out, item)
			continue
		}
		p, _ := obj["path"].(string)
		var exact *Grant
		if isWildcard(obj) {
			exact = exactWildcardGrant(obj)
		}
		switch {
		case i == control:
			// its pattern has no braces: nothing to expand
			if key, ok := s3Key(obj["url"]); ok {
				g := Grant{Write: true, Scope: ScopeNamePrefix, Key: controlFilesPrefix}
				if key != "" {
					g.Key = path.Join(key, controlFilesPrefix)
				}
				grants[len(out)] = g
			}
			out = append(out, obj)
		case exact != nil:
			grants[len(out)] = *exact
			out = append(out, obj)
		case control >= 0 && isWildcard(obj) && taskscope.ControlFilesOnly(p, controlDir) != p:
			clone := cloneMap(obj)
			clone["path"] = taskscope.ControlFilesOnly(p, controlDir)
			out = append(out, clone)
		case isWildcard(obj) && strings.ContainsRune(p, '{'):
			for _, alt := range expandBraces(p) {
				clone := cloneMap(obj)
				clone["path"] = alt
				out = append(out, clone)
			}
		case cfg.OptionalFileOutputs && !isWildcard(obj) && outputType(obj) == "FILE":
			rewritten := optionalFileOutput(obj)
			if rewritten["path"] != obj["path"] {
				key, ok := s3Key(obj["url"])
				dir, dirOK := s3Key(rewritten["url"])
				if !ok || !dirOK || key == "" || strings.HasSuffix(key, "/") || dir != strings.TrimSuffix(key, path.Base(key)) {
					// the URL isn't the object's directory: the filer
					// would upload elsewhere, so send the output as it is
					out = append(out, obj)
					continue
				}
				grants[len(out)] = Grant{Write: true, Scope: ScopeObject, Key: key}
			}
			out = append(out, rewritten)
		default:
			out = append(out, obj)
		}
	}
	task["outputs"] = out
	return grants
}

// exactWildcardGrant returns the grant of an exact wildcard output: the
// key of its name below its URL's key, as a file or a directory
// (outputglob.TreeKey). It returns nil for every other output, which keeps
// the grant for the keys below its URL.
func exactWildcardGrant(obj map[string]any) *Grant {
	p, _ := obj["path"].(string)
	prefix, _ := obj["path_prefix"].(string)
	urlKey, ok := s3Key(obj["url"])
	if !ok {
		return nil
	}
	key, ok := outputglob.TreeKey(urlKey, p, prefix)
	if !ok {
		return nil
	}
	return &Grant{Write: true, Scope: ScopeTree, Key: key}
}

// s3Key returns the key of an s3://<bucket>/<key> URL.
func s3Key(raw any) (string, bool) {
	s, _ := raw.(string)
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "s3" || u.Host == "" {
		return "", false
	}
	return strings.TrimPrefix(u.Path, "/"), true
}

func isWildcard(output map[string]any) bool {
	p, _ := output["path"].(string)
	prefix, _ := output["path_prefix"].(string)
	return prefix != "" || strings.ContainsAny(p, "*?[")
}

func outputType(output map[string]any) string {
	t, _ := output["type"].(string)
	if t == "" {
		return "FILE"
	}
	return t
}

// optionalFileOutput rewrites a FILE output as a wildcard matching only that
// file: the last character c of the name becomes the class [*c]. The path
// then contains `*`, which some servers (Funnel) require to treat it as a
// wildcard, but the class matches c (or a literal `*`), nothing else. The
// output URL becomes its directory and path_prefix the file's directory, so
// the uploaded object's URL is unchanged. Outputs this can't be done for
// are returned as they are.
func optionalFileOutput(output map[string]any) map[string]any {
	p, _ := output["path"].(string)
	rawURL, _ := output["url"].(string)
	dir, name := path.Split(p)
	if name == "" || dir == "" || strings.ContainsAny(name, `*?[]\`) {
		return output
	}
	u, err := url.Parse(rawURL)
	if err != nil || path.Base(u.Path) != name {
		return output // the object isn't named after the file
	}
	last := name[len(name)-1:]
	clone := cloneMap(output)
	clone["path"] = dir + name[:len(name)-1] + "[*" + last + "]"
	clone["path_prefix"] = strings.TrimSuffix(dir, "/")
	clone["url"] = strings.TrimSuffix(rawURL, url.PathEscape(name))
	if clone["url"] == rawURL {
		clone["url"] = strings.TrimSuffix(rawURL, name)
	}
	return clone
}

// expandBraces expands shell-style brace alternatives, e.g.
// "*{a,b}{,_1}.gz" → "*a.gz", "*a_1.gz", "*b.gz", "*b_1.gz". Text without
// a complete brace group with a top-level comma is returned as it is.
func expandBraces(s string) []string {
	open := -1
	depth := 0
	for i, r := range s {
		switch r {
		case '{':
			if depth == 0 {
				open = i
			}
			depth++
		case '}':
			if depth == 0 {
				continue
			}
			depth--
			if depth > 0 {
				continue
			}
			alts := splitTopLevel(s[open+1 : i])
			if len(alts) < 2 {
				// "{x}" is no alternative; expand the rest
				var out []string
				for _, rest := range expandBraces(s[i+1:]) {
					out = append(out, s[:i+1]+rest)
				}
				return out
			}
			var out []string
			for _, alt := range alts {
				out = append(out, expandBraces(s[:open]+alt+s[i+1:])...)
			}
			return dedupe(out)
		}
	}
	return []string{s}
}

func splitTopLevel(s string) []string {
	var parts []string
	depth, start := 0, 0
	for i, r := range s {
		switch r {
		case '{':
			depth++
		case '}':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func cloneMap(m map[string]any) map[string]any {
	c := make(map[string]any, len(m))
	for k, v := range m {
		c[k] = v
	}
	return c
}

// controlFilesPrefix starts the names of Nextflow's control files.
const controlFilesPrefix = ".command."

// controlFilesOutput returns a wildcard output for all of a Nextflow task's
// control files (.command.env, .command.trace, ...), or nil if the task
// isn't one. nf-ga4gh declares only .command.out/.err/.log and .exitcode,
// but Nextflow reads others back from the work directory, e.g.
// .command.env for `env` and `eval` outputs. Conquest's own filer uploads
// them next to .exitcode (internal/filer); this asks a remote endpoint to do
// the same. The pattern doesn't match the task's inputs .command.sh,
// .command.run and .command.in: the gateway refuses their upload, and the
// endpoint would then fail the task.
func controlFilesOutput(outputs []any) map[string]any {
	for _, item := range outputs {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		p, _ := obj["path"].(string)
		u, _ := obj["url"].(string)
		dir, dirURL, ok := taskscope.ControlFilesOf(taskscope.Entry{URL: u, Path: p})
		if !ok {
			continue
		}
		return map[string]any{
			"path":        dir + "/" + taskscope.ControlFilesPattern,
			"path_prefix": dir,
			"url":         dirURL,
			"type":        "FILE",
		}
	}
	return nil
}
