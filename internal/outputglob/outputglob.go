// Package outputglob recognises exact wildcards among TES wildcard outputs:
// patterns that match exactly one name, as nf-ga4gh writes them for outputs
// that may be a file or a directory (an output without a type: `index`
// becomes `inde[*x]` on the work dir). A TES server uploads each match of a
// wildcard as a file or a directory, whichever it is, so such an output
// writes the object of its name or the keys below it, nothing else.
//
// Recognising them lets Conquest grant only that name instead of the keys
// below the output's URL. Anything this package doesn't accept is a real
// glob for Conquest, as before.
package outputglob

import "strings"

// ExactName returns the path an exact wildcard output names, relative to
// its path_prefix, e.g. "index" for path "/work/inde[*x]" with path_prefix
// "/work", or "stats/n_seqs" for "/work/stat[s]/n_seq[*s]".
//
// The path, below path_prefix, must consist of literal characters and
// single-character bracket expressions, and its last segment must hold
// exactly one marker `[*c]`, with c an ASCII letter, digit or underscore:
//
//   - a literal character is any character but `*`, `?`, `[`, `\`, `{`, `}`
//     and `/` (which separates segments); a bare `]` is literal;
//   - `[x]`, with x an ASCII letter, digit or underscore or one of `*`, `?`
//     and `[`, is the character x;
//   - `[*c]` is the character c. It matches a literal `*` as well, which
//     the grant for c leaves out: a server's upload of such a match is
//     refused, not widened.
//
// These forms mean the same in Go's path.Match and filepath.Match (Funnel;
// the tests check each accepted form against them) and, going by their
// documented syntax, Python's fnmatch and glob (TESK, Poiesis). Everything
// else is
// refused: other glob characters, other bracket expressions (negations,
// ranges, `]`, `-`, `\` and anything that servers read differently), brace
// groups (Conquest expands them without regard to brackets), a marker
// outside the last segment or more than one, empty, "." and ".." segments,
// a path not below path_prefix, and a path_prefix that is empty or has glob
// characters.
func ExactName(path, pathPrefix string) (string, bool) {
	if pathPrefix == "" || strings.ContainsAny(pathPrefix, `*?[]\{}`) {
		return "", false
	}
	rest, ok := strings.CutPrefix(path, strings.TrimSuffix(pathPrefix, "/")+"/")
	if !ok || rest == "" {
		return "", false
	}
	segments := strings.Split(rest, "/")
	names := make([]string, len(segments))
	for i, seg := range segments {
		name, markers, ok := literal(seg)
		last := i == len(segments)-1
		if !ok || name == "" || name == "." || name == ".." || (last && markers != 1) || (!last && markers != 0) {
			return "", false
		}
		names[i] = name
	}
	return strings.Join(names, "/"), true
}

// TreeKey returns the key an exact wildcard output writes, as a file or
// as the directory of the keys below it: its name (ExactName) below
// urlKey, the key of the output's URL. It returns false for every other
// output, and for a urlKey that is empty or ends in "//", where the key of
// a match isn't certain; those outputs keep the grant for the keys below
// their URL.
func TreeKey(urlKey, path, pathPrefix string) (string, bool) {
	name, ok := ExactName(path, pathPrefix)
	key := strings.TrimSuffix(urlKey, "/")
	if !ok || key == "" || strings.HasSuffix(key, "/") {
		return "", false
	}
	return key + "/" + name, true
}

// literal decodes one path segment into the name it matches and counts its
// markers `[*c]`; ok is false for anything that isn't a single name.
func literal(seg string) (name string, markers int, ok bool) {
	var b strings.Builder
	for i := 0; i < len(seg); i++ {
		switch ch := seg[i]; ch {
		case '*', '?', '\\', '{', '}':
			return "", 0, false
		case '[':
			end := strings.IndexByte(seg[i+1:], ']')
			if end < 0 {
				return "", 0, false
			}
			class := seg[i+1 : i+1+end]
			switch {
			case len(class) == 1 && (plain(class[0]) || strings.IndexByte("*?[", class[0]) >= 0):
				b.WriteByte(class[0])
			case len(class) == 2 && class[0] == '*' && plain(class[1]):
				b.WriteByte(class[1])
				markers++
			default:
				return "", 0, false
			}
			i += 1 + end
		default:
			b.WriteByte(ch)
		}
	}
	return b.String(), markers, true
}

// plain reports whether ch is an ASCII letter, digit or underscore, which
// every glob implementation reads the same inside a bracket expression.
func plain(ch byte) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_'
}
