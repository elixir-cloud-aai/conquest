package taskscope

import (
	"path"
	"strings"
	"testing"
)

func entry(url, path, typ string) Entry { return Entry{URL: url, Path: path, Type: typ} }

func wildcard(url, path, prefix string) Entry {
	return Entry{URL: url, Path: path, PathPrefix: prefix, Type: "FILE"}
}

func TestAllowsWrite(t *testing.T) {
	s := New(
		[]Entry{
			entry("s3://b/run/work/ab/.command.sh", "/work/.command.sh", ""),
			entry("s3://b/run/work/ab/.command.run", "/work/.command.run", "FILE"),
			entry("s3://b/run/work/ab/untyped/in.txt", "/work/untyped/in.txt", "FILE"),
			entry("s3://b/run/work/ab/tree/in.txt", "/work/tree/in.txt", "FILE"),
			entry("s3://b/run/dir", "/work/dir", "DIRECTORY"),
			entry("https://example.org/run/x", "/work/x", "FILE"),
		},
		[]Entry{
			entry("s3://b/run/work/ab/.exitcode", "/work/.exitcode", "FILE"),
			wildcard("s3://b/run/work/ab", "/work/*.txt", "/work"),
			wildcard("s3://b/run/work/ab", "/work/tre[*e]", "/work"),
			entry("s3://b/run/work/cd/untyped", "/work/untyped", "FILE"),
			entry("s3://b/run/work/ab/untyped", "/work/untyped", ""),
			entry("s3://b/run/dir/out.txt", "/work/dir/out.txt", "FILE"),
			entry("s3://b/run/results", "/work/results", "DIRECTORY"),
			entry("s3://b", "/work/bucket", "FILE"),
			entry("s3://b//", "/work/bucket2", "FILE"),
		},
	)
	for key, want := range map[string]bool{
		"run/work/ab/.exitcode":         true,
		"run/work/ab/a.txt":             true, // wildcard
		"run/work/ab/.command.sh":       false,
		"run/work/ab/.command.run":      false,
		"run/work/ab/untyped/out.txt":   true,  // a FILE output that is a directory
		"run/work/ab/untyped/in.txt":    false, // ... never covers an input
		"run/work/ab/tree/in.txt":       false, // nor does an exact wildcard
		"run/work/cd/untyped/a/b":       true,
		"run/work/cd/untyped":           true,
		"run/work/cd/untyped2":          false,
		"run/work/cd/sibling":           false, // next to a FILE output
		"run/work/cd/.command.out":      false, // no .exitcode there
		"run/dir/out.txt":               true,  // an output below a DIRECTORY input
		"run/dir/other.txt":             false,
		"run/results/a/b":               true,
		"run/other":                     false,
		"run/work/ab2/.command.out":     false,
		"unrelated/key":                 false, // an output naming only the bucket
		"run/work/abc/.command.env/../": false,
		// spellings of an input's key that some stores (SeaweedFS, MinIO)
		// take for the same object
		"run/work/ab//.command.sh":          false,
		"run/work/ab/\\.command.sh":         false,
		"run/work/ab/.command.sh/":          false,
		"run/work/ab/untyped\\in.txt":       false,
		"run/work/ab/untyped//in.txt":       false,
		"run/work/ab/untyped/x\\..\\in.txt": false,
		"run/work/ab//a.txt":                true,
	} {
		if got := s.AllowsWrite("b", key); got != want {
			t.Errorf("AllowsWrite(%q) = %v, want %v", key, got, want)
		}
	}
	if s.AllowsWrite("other", "run/results/a") {
		t.Error("another bucket allowed")
	}
}

// Without a wildcard, a Nextflow task may write its declared outputs and the
// control files next to .exitcode, nothing else in its work directory.
func TestAllowsWriteControlFiles(t *testing.T) {
	for _, dir := range []string{"run/work/ab/", ""} {
		s := New(nil, []Entry{entry("s3://b/"+dir+".exitcode", "/work/.exitcode", "FILE")})
		for name, want := range map[string]bool{
			".command.out": true, ".command.err": true, ".command.log": true,
			".command.env": true, ".command.trace": true, ".command.begin": true,
			// inputs, also where a task doesn't declare them
			".command.sh": false, ".command.run": false, ".command.in": false, ".command.stage": false,
			".command.": false, "report.html": false, ".command.out/x": false, "sub/.command.out": false,
		} {
			if got := s.AllowsWrite("b", dir+name); got != want {
				t.Errorf("AllowsWrite(%q) = %v, want %v", dir+name, got, want)
			}
		}
	}
}

func TestAllowsReadAndList(t *testing.T) {
	s := New([]Entry{entry("s3://b/run/a.txt", "/a", ""), entry("s3://b/run/dir/", "/d", "DIRECTORY")},
		[]Entry{entry("s3://b/run/out", "/out", "")})
	for key, want := range map[string]bool{"run/a.txt": true, "run/a.txt2": false, "run/dir/x": true, "run/dir2/x": false, "run/out": false} {
		if got := s.AllowsRead("b", key); got != want {
			t.Errorf("AllowsRead(%q) = %v", key, got)
		}
	}
	if !s.AllowsList("b", "run/dir/") || !s.AllowsList("b", "run/dir/sub/") || s.AllowsList("b", "run/") || s.AllowsList("b", "run/out/") {
		t.Error("listing outside, or not within, the DIRECTORY input")
	}
	if !s.IsInput("b", "run/a.txt") || s.IsInput("b", "run/dir/x") || s.IsInput("c", "run/a.txt") {
		t.Error("IsInput")
	}
}

func TestConflict(t *testing.T) {
	script := entry("s3://b/run/work/ab/.command.sh", "/work/.command.sh", "FILE")
	data := entry("s3://b/run/data.txt", "/work/data.txt", "")
	for name, tc := range map[string]struct {
		in, out []Entry
		want    bool
	}{
		"same key":                        {[]Entry{data}, []Entry{entry("s3://b/run/data.txt", "/work/new.txt", "FILE")}, true},
		"same key, escaped differently":   {[]Entry{entry("s3://b/run/a%2Db", "/a", "")}, []Entry{entry("s3://b/run/a-b", "/b", "")}, true},
		"exact wildcard with its name":    {[]Entry{data}, []Entry{wildcard("s3://b/run", "/work/data.tx[*t]", "/work")}, true},
		"DIRECTORY output covers it":      {[]Entry{data}, []Entry{entry("s3://b/run/", "/work/out", "DIRECTORY")}, true},
		"DIRECTORY output on the bucket":  {[]Entry{data}, []Entry{entry("s3://b", "/work/out", "DIRECTORY")}, true},
		"DIRECTORY output, sibling":       {[]Entry{data}, []Entry{entry("s3://b/run/dat", "/work/out", "DIRECTORY")}, false},
		"genuine wildcard":                {[]Entry{script}, []Entry{wildcard("s3://b/run/work/ab", "/work/*.txt", "/work")}, false},
		"DIRECTORY wildcard":              {[]Entry{script}, []Entry{{URL: "s3://b/run/work/ab", Path: "/work/out*", PathPrefix: "/work", Type: "DIRECTORY"}}, false},
		"DIRECTORY wildcard, brackets":    {[]Entry{script}, []Entry{{URL: "s3://b/run/work/ab", Path: "/work/part_[12]", PathPrefix: "/work", Type: "DIRECTORY"}}, false},
		"output below a DIRECTORY input":  {[]Entry{entry("s3://b/run/", "/in", "DIRECTORY")}, []Entry{entry("s3://b/run/out", "/in/out", "")}, false},
		"input below a FILE output's key": {[]Entry{entry("s3://b/run/x/in", "/x/in", "")}, []Entry{entry("s3://b/run/x", "/x", "")}, false},
		"another bucket":                  {[]Entry{data}, []Entry{entry("s3://c/run/data.txt", "/o", "")}, false},
		"not s3":                          {[]Entry{entry("https://h/x", "/x", "")}, []Entry{entry("https://h/x", "/x", "")}, false},
		"same object, other spelling":     {[]Entry{data}, []Entry{entry("s3://b//run//data.txt", "/o", "")}, true},
		"DIRECTORY, other spelling":       {[]Entry{data}, []Entry{entry("s3://b//run//", "/o", "DIRECTORY")}, true},
		// no glob for Conquest's filer, which uploads them to their URL
		"path_prefix without a glob":  {[]Entry{data}, []Entry{wildcard("s3://b/run/data.txt", "/work/o", "/work")}, true},
		"bracket without path_prefix": {[]Entry{data}, []Entry{entry("s3://b/run/data.txt", "/work/o[1].txt", "")}, true},
		"inline content":              {[]Entry{entry("", "/x", "")}, []Entry{entry("s3://b/x", "/x", "")}, false},
	} {
		err := Conflict(tc.in, tc.out)
		if (err != nil) != tc.want {
			t.Errorf("%s: err = %v, want one: %v", name, err, tc.want)
		}
		if err != nil && (!strings.Contains(err.Error(), tc.in[0].URL) || !strings.Contains(err.Error(), tc.out[0].URL)) {
			t.Errorf("%s: %q doesn't name both entries", name, err)
		}
	}
}

// The pattern goes to remote TES servers as well: it must read the same in
// Go's path.Match and Python's fnmatch, so no negated class.
func TestControlFilesPattern(t *testing.T) {
	if strings.ContainsAny(ControlFilesPattern, "!^\\{") {
		t.Errorf("pattern %q isn't portable", ControlFilesPattern)
	}
	if _, err := path.Match(ControlFilesPattern, "x"); err != nil {
		t.Error(err)
	}
}

func TestHasDotSegment(t *testing.T) {
	for key, want := range map[string]bool{"a/../b": true, "./a": true, "a/.": true, "a/..b/c.": false, `a\..\b`: true, `a\b`: false, ".command.sh": false} {
		if got := HasDotSegment(key); got != want {
			t.Errorf("HasDotSegment(%q) = %v", key, got)
		}
	}
}
