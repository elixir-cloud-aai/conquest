package outputglob

import (
	"path"
	"path/filepath"
	"testing"
)

// Exact wildcards, as nf-ga4gh builds them for outputs without a type,
// name exactly one path relative to their path_prefix.
func TestExactName(t *testing.T) {
	for _, tc := range []struct{ path, prefix, want string }{
		{"/work/inde[*x]", "/work", "index"},
		{"/work/salmon_2.11.[*0]", "/work", "salmon_2.11.0"},
		{"/work/BismarkInde[*x]", "/work", "BismarkIndex"},
		{"/work/[*x]", "/work", "x"},
		{"/work/my_dir[*_]", "/work", "my_dir_"},
		{"/work/inde[*x]", "/work/", "index"}, // path_prefix with a trailing slash
		{"/inde[*x]", "/", "index"},           // path_prefix at the root
		// literal characters after the class (the last letter, digit or
		// underscore is bracketed)
		{"/work/ou[*t]~", "/work", "out~"},
		{"/work/[*a]-", "/work", "a-"},
		{"/work/[*a].", "/work", "a."},
		// single-character classes are literal characters
		{"/work/a[[]1].tx[*t]", "/work", "a[1].txt"},
		{"/work/a[?][*b]-", "/work", "a?b-"},
		{"/work/[*a][*]", "/work", "a*"},
		// outputs in subdirectories (stat[s]/...: rooted at the work dir)
		{"/work/stat[s]/n_seq[*s]", "/work", "stats/n_seqs"},
		{"/work/ou[t]/su[*b]", "/work", "out/sub"},
		{"/work/out/su[*b]", "/work", "out/sub"},
	} {
		got, ok := ExactName(tc.path, tc.prefix)
		if !ok || got != tc.want {
			t.Errorf("ExactName(%q, %q) = %q, %v; want %q, true", tc.path, tc.prefix, got, ok, tc.want)
		}
	}
}

// Anything else is no exact wildcard: callers keep treating it as a real
// glob (a grant for the keys below its URL), never as a narrower name.
func TestExactNameRefuses(t *testing.T) {
	for _, tc := range []struct{ path, prefix, why string }{
		{"/work/*.txt", "/work", "a genuine wildcard"},
		{"/work/index*", "/work", "trailing star"},
		{"/work/stats/--*", "/work", "trailing star (no plain character to bracket)"},
		{"/work/inde?", "/work", "question mark"},
		{"/work/inde[*x]*", "/work", "star after the class"},
		{"/work/*/inde[*x]", "/work", "star in a directory"},
		{"/work/in[*d]e[*x]", "/work", "two exact classes"},
		{"/work/in[*d]/index", "/work", "exact class in a directory"},
		{"/work/index", "/work", "no exact class (no wildcard at all)"},
		{"/work/inde[x]", "/work", "a plain class, no star"},
		{"/work/inde[*xy]", "/work", "class with two characters besides the star"},
		{"/work/inde[*]", "/work", "star class without a character"},
		{"/work/inde[x*]", "/work", "star last in the class"},
		{"/work/inde[*.]", "/work", "dot is never bracketed"},
		{"/work/inde[*-]", "/work", "dash: invalid for Go's filepath.Match"},
		{"/work/inde[*]]", "/work", "closing bracket"},
		{"/work/inde[*\\]", "/work", "backslash in the class"},
		{"/work/inde[*x", "/work", "unterminated class"},
		{"/work/a[!b][*c]", "/work", "negated class"},
		{"/work/a[^b][*c]", "/work", "negated class (caret)"},
		{"/work/a[a-z][*c]", "/work", "range"},
		{"/work/a[ab][*c]", "/work", "class with two characters"},
		{"/work/a[]][*c]", "/work", "class of a closing bracket"},
		{"/work/a[-][*c]", "/work", "class of a dash"},
		{"/work/a[\\\\]b.tx[*t]", "/work", "backslash classes differ between servers"},
		{"/work/a\\b.tx[*t]", "/work", "backslash escape"},
		{"/work/{x,y}.tx[*t]", "/work", "brace group (Conquest expands it ignoring brackets)"},
		{"/work/{x}.tx[*t]", "/work", "brace"},
		{"/work/x}.tx[*t]", "/work", "closing brace"},
		{"/work/inde[*x]", "", "no path_prefix"},
		{"/work/inde[*x]", "/other", "path not below path_prefix"},
		{"/workx/inde[*x]", "/work", "path_prefix is no directory of path"},
		{"/work", "/work", "path is path_prefix"},
		{"/work/", "/work", "nothing below path_prefix"},
		{"/wo[r]k/inde[*x]", "/wo[r]k", "glob characters in path_prefix"},
		{"/w*/inde[*x]", "/w*", "star in path_prefix"},
		{"/work/../inde[*x]", "/work", "dot-dot segment"},
		{"/work/./inde[*x]", "/work", "dot segment"},
		{"/work/a/../inde[*x]", "/work", "dot-dot segment below"},
		{"/work//inde[*x]", "/work", "empty segment"},
		{"/work/inde[*x]/", "/work", "trailing slash"},
		{"/work/[.]/inde[*x]", "/work", "class that spells a dot segment"},
		{"/work/[.][.]/inde[*x]", "/work", "classes that spell a dot-dot segment"},
	} {
		if got, ok := ExactName(tc.path, tc.prefix); ok {
			t.Errorf("%s: ExactName(%q, %q) = %q, true; want false", tc.why, tc.path, tc.prefix, got)
		}
	}
}

// Every accepted pattern matches its name, in Go's glob as Funnel uses it,
// and no sibling name: it is what the TES server uploads.
func TestExactNameMatchesOnlyItsName(t *testing.T) {
	for _, p := range []string{
		"/work/inde[*x]", "/work/salmon_2.11.[*0]", "/work/BismarkInde[*x]", "/work/[*x]", "/work/my_dir[*_]",
		"/work/ou[*t]~", "/work/[*a]-", "/work/[*a].", "/work/a[[]1].tx[*t]", "/work/a[?][*b]-", "/work/[*a][*]",
		"/work/stat[s]/n_seq[*s]", "/work/ou[t]/su[*b]", "/work/out/su[*b]",
	} {
		name, ok := ExactName(p, "/work")
		if !ok {
			t.Fatalf("ExactName(%q) refused", p)
		}
		if m, err := filepath.Match(p, "/work/"+name); err != nil || !m {
			t.Errorf("%q doesn't match its name %q (err %v)", p, name, err)
		}
		for _, sibling := range []string{name + "2", name + ".bak", name[:len(name)-1], "x" + name} {
			if sibling == "" {
				continue
			}
			if m, _ := path.Match(p, "/work/"+sibling); m {
				t.Errorf("%q matches sibling %q", p, sibling)
			}
		}
	}
}

// TreeKey puts the name below the URL's key, and refuses URLs where the
// key of a match isn't certain; the remote backend and the storage
// gateway both use it, so their grants agree.
func TestTreeKey(t *testing.T) {
	for _, tc := range []struct {
		urlKey, path, prefix, want string
		ok                         bool
	}{
		{"run/work/ab", "/work/inde[*x]", "/work", "run/work/ab/index", true},
		{"run/work/ab/", "/work/inde[*x]", "/work", "run/work/ab/index", true},
		{"run/work/ab", "/work/ou[t]/su[*b]", "/work", "run/work/ab/out/sub", true},
		{"", "/work/inde[*x]", "/work", "", false},
		{"/", "/work/inde[*x]", "/work", "", false},
		{"run/work/ab//", "/work/inde[*x]", "/work", "", false},
		{"run/work/ab", "/work/*.txt", "/work", "", false},
	} {
		got, ok := TreeKey(tc.urlKey, tc.path, tc.prefix)
		if got != tc.want || ok != tc.ok {
			t.Errorf("TreeKey(%q, %q, %q) = %q, %v; want %q, %v", tc.urlKey, tc.path, tc.prefix, got, ok, tc.want, tc.ok)
		}
	}
}
