package remote

import (
	"path"
	"reflect"
	"slices"
	"testing"
)

func TestExpandBraces(t *testing.T) {
	for in, want := range map[string][]string{
		"/work/*.html":                    {"/work/*.html"},
		"/work/*report.{html,txt}":        {"/work/*report.html", "/work/*report.txt"},
		"/work/*unpaired{,_1,_2}.fq.gz":   {"/work/*unpaired.fq.gz", "/work/*unpaired_1.fq.gz", "/work/*unpaired_2.fq.gz"},
		"/w/*{3prime,trimmed}{,_1}.fq.gz": {"/w/*3prime.fq.gz", "/w/*3prime_1.fq.gz", "/w/*trimmed.fq.gz", "/w/*trimmed_1.fq.gz"},
		"/w/{a,{b,c}d}.txt":               {"/w/a.txt", "/w/bd.txt", "/w/cd.txt"},
		"/w/{x}{a,b}":                     {"/w/{x}a", "/w/{x}b"},
		"/w/unbalanced{a,b":               {"/w/unbalanced{a,b"},
		"/w/{a,a}":                        {"/w/a"},
	} {
		if got := expandBraces(in); !slices.Equal(got, want) {
			t.Errorf("expandBraces(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOptionalFileOutputMatchesOnlyItsFile(t *testing.T) {
	out := optionalFileOutput(map[string]any{
		"path": "/work/x.bam.bai",
		"url":  "s3://conquest/run/work/ab/x.bam.bai",
	})

	if out["path"] != "/work/x.bam.ba[*i]" || out["path_prefix"] != "/work" || out["url"] != "s3://conquest/run/work/ab/" {
		t.Fatalf("output = %v", out)
	}
	pattern := out["path"].(string)
	for name, want := range map[string]bool{
		"/work/x.bam.bai":   true,
		"/work/x.bam.ba":    false,
		"/work/x.bam.baii":  false,
		"/work/x.bam.bai.1": false,
		"/work/x.bam.bax":   false,
	} {
		if ok, _ := path.Match(pattern, name); ok != want {
			t.Errorf("%q matches %q: %v, want %v", pattern, name, ok, want)
		}
	}
}

func TestOptionalFileOutputKeepsOutputsItCantRewrite(t *testing.T) {
	for _, out := range []map[string]any{
		{"path": "/work/x.txt", "url": "s3://conquest/run/other-name.txt"}, // object named differently
		{"path": "x.txt", "url": "s3://conquest/run/x.txt"},                // no directory
		{"path": "/work/x[1].txt", "url": "s3://conquest/run/x[1].txt"},    // glob characters
	} {
		if got := optionalFileOutput(out); got["path"] != out["path"] || got["path_prefix"] != nil {
			t.Errorf("rewrote %v to %v", out, got)
		}
	}
}

func TestOptionalFileOutputEscapedURL(t *testing.T) {
	out := optionalFileOutput(map[string]any{
		"path": "/work/out file.txt",
		"url":  "s3://conquest/run/out%20file.txt",
	})

	if out["url"] != "s3://conquest/run/" {
		t.Fatalf("url = %v", out["url"])
	}
}

func TestRewriteOutputs(t *testing.T) {
	task := map[string]any{"outputs": []any{
		map[string]any{"path": "/work/*report.{html,txt}", "path_prefix": "/work", "url": "s3://b/d"},
		map[string]any{"path": "/work/a.txt", "url": "s3://b/d/a.txt"},
		map[string]any{"path": "/work/dir", "url": "s3://b/d/dir", "type": "DIRECTORY"},
	}}

	rewriteOutputs(task, &EndpointConfig{OptionalFileOutputs: true})

	var paths []string
	for _, o := range task["outputs"].([]any) {
		paths = append(paths, o.(map[string]any)["path"].(string))
	}
	want := []string{"/work/*report.html", "/work/*report.txt", "/work/a.tx[*t]", "/work/dir"}
	if !slices.Equal(paths, want) {
		t.Errorf("paths = %q, want %q", paths, want)
	}

	plain := map[string]any{"outputs": []any{map[string]any{"path": "/work/a.txt", "url": "s3://b/d/a.txt"}}}
	rewriteOutputs(plain, &EndpointConfig{})
	if p := plain["outputs"].([]any)[0].(map[string]any)["path"]; p != "/work/a.txt" {
		t.Errorf("without optional_file_outputs: path = %v", p)
	}
}

func TestNextflowControlFilesAreRequested(t *testing.T) {
	task := map[string]any{"outputs": []any{
		map[string]any{"path": "/work/.command.out", "url": "s3://b/run/work/ab/.command.out"},
		map[string]any{"path": "/work/.exitcode", "url": "s3://b/run/work/ab/.exitcode"},
	}}

	rewriteOutputs(task, &EndpointConfig{TESVersion: TES11})

	outs := task["outputs"].([]any)
	last := outs[len(outs)-1].(map[string]any)
	if len(outs) != 3 || last["path"] != "/work/.command.[a-hj-qt-z]*" || last["path_prefix"] != "/work" || last["url"] != "s3://b/run/work/ab" {
		t.Fatalf("outputs = %v", outs)
	}
	for name, want := range map[string]bool{
		".command.out": true, ".command.err": true, ".command.log": true, ".command.env": true, ".command.trace": true,
		".command.sh": false, ".command.run": false, ".command.in": false, // the task's inputs
	} {
		if ok, _ := path.Match(last["path"].(string), "/work/"+name); ok != want {
			t.Errorf("pattern matches %s: %v, want %v", name, ok, want)
		}
	}

	tes10 := map[string]any{"outputs": []any{map[string]any{"path": "/work/.exitcode", "url": "s3://b/x/.exitcode"}}}
	rewriteOutputs(tes10, &EndpointConfig{TESVersion: TES10})
	if len(tes10["outputs"].([]any)) != 1 {
		t.Error("wildcard added for a TES 1.0 endpoint")
	}

	other := map[string]any{"outputs": []any{map[string]any{"path": "/out/result.txt", "url": "s3://b/result.txt"}}}
	rewriteOutputs(other, &EndpointConfig{TESVersion: TES11})
	if len(other["outputs"].([]any)) != 1 {
		t.Error("wildcard added for a task without .exitcode")
	}
}

// A declared pattern for all control files would upload the task's inputs,
// which the gateway refuses.
func TestDeclaredControlFilePatternsLeaveOutInputs(t *testing.T) {
	for p, want := range map[string]string{
		"/work/.command.*":     "/work/.command.[a-hj-qt-z]*",
		"/work/.command*":      "/work/.command.[a-hj-qt-z]*",
		"/work/sub/.command.*": "/work/sub/.command.*",
		"/work/.command.o*":    "/work/.command.o*",
	} {
		task := map[string]any{"outputs": []any{
			map[string]any{"path": p, "path_prefix": "/work", "url": "s3://b/run/work/ab"},
			map[string]any{"path": "/work/.exitcode", "url": "s3://b/run/work/ab/.exitcode"},
		}}
		rewriteOutputs(task, &EndpointConfig{TESVersion: TES11})
		if got := task["outputs"].([]any)[0].(map[string]any)["path"]; got != want {
			t.Errorf("%s sent as %v, want %s", p, got, want)
		}
	}
}

// The grants rewriteOutputs returns are keyed by the final outputs' index,
// after brace expansion and with the control files output appended.
func TestRewriteOutputsGrantIndices(t *testing.T) {
	task := map[string]any{"outputs": []any{
		map[string]any{"url": "s3://b/run/work/ab", "path": "/work/*{1,2}.fq", "path_prefix": "/work"},
		map[string]any{"url": "s3://b/run/out/report.txt", "path": "/work/report.txt"},
		map[string]any{"url": "s3://b/run/work/ab/.exitcode", "path": "/work/.exitcode"},
	}}

	grants := rewriteOutputs(task, &EndpointConfig{TESVersion: TES11, OptionalFileOutputs: true})

	outs := task["outputs"].([]any)
	if len(outs) != 5 {
		t.Fatalf("outputs = %v", outs)
	}
	want := map[int]Grant{
		2: {Write: true, Scope: ScopeObject, Key: "run/out/report.txt"},
		3: {Write: true, Scope: ScopeObject, Key: "run/work/ab/.exitcode"},
		4: {Write: true, Scope: ScopeNamePrefix, Key: "run/work/ab/.command."},
	}
	if !reflect.DeepEqual(grants, want) {
		t.Errorf("grants = %v, want %v", grants, want)
	}
	if outs[4].(map[string]any)["path"] != "/work/.command.[a-hj-qt-z]*" {
		t.Errorf("control files output = %v", outs[4])
	}
}

// Rewritten outputs whose URL isn't their object's directory, and control
// files of unusual work directories, keep grants that match the uploads.
func TestRewriteOutputsGrantEdgeCases(t *testing.T) {
	task := map[string]any{"outputs": []any{
		map[string]any{"url": "s3://b/run/d/x/", "path": "/w/x"},
		map[string]any{"url": "s3://b/run/w{a,b}/.exitcode", "path": "/w{a,b}/.exitcode"},
	}}

	grants := rewriteOutputs(task, &EndpointConfig{TESVersion: TES11, OptionalFileOutputs: true})

	outs := task["outputs"].([]any)
	if p := outs[0].(map[string]any)["path"]; p != "/w/x" {
		t.Errorf("output with a key ending in / was rewritten: %v", outs[0])
	}
	if _, ok := grants[0]; ok {
		t.Errorf("grant for an output sent as it is: %v", grants[0])
	}
	last := len(outs) - 1
	if g := grants[last]; g.Scope != ScopeNamePrefix || g.Key != "run/w{a,b}/.command." {
		t.Errorf("control files grant = %+v (outputs %v)", g, outs)
	}

	root := map[string]any{"outputs": []any{map[string]any{"url": "s3://b/.exitcode", "path": "/w/.exitcode"}}}
	grants = rewriteOutputs(root, &EndpointConfig{TESVersion: TES11})
	if g := grants[1]; g.Scope != ScopeNamePrefix || g.Key != ".command." {
		t.Errorf("control files grant at the bucket root = %+v", g)
	}
}

// An exact wildcard (nf-ga4gh's rendering of an output without a type, e.g.
// `inde[*x]` on the work dir) gets a grant for its name, as a file or a
// directory, never for the whole work dir; genuine wildcards keep the
// grant for the keys below their URL.
func TestRewriteOutputsExactWildcardGrants(t *testing.T) {
	task := map[string]any{"outputs": []any{
		map[string]any{"url": "s3://b/run/work/ab", "path": "/work/inde[*x]", "path_prefix": "/work"},
		map[string]any{"url": "s3://b/run/work/ab/", "path": "/work/salmon_2.11.[*0]", "path_prefix": "/work", "type": "DIRECTORY"},
		map[string]any{"url": "s3://b/run/work/ab", "path": "/work/ou[t]/su[*b]", "path_prefix": "/work"},
		map[string]any{"url": "s3://b/run/work/ab", "path": "/work/*.txt", "path_prefix": "/work"},
		map[string]any{"url": "s3://b/run/work/ab", "path": "/work/stats/--*", "path_prefix": "/work"},
		map[string]any{"url": "s3://b/run/work/ab", "path": "/work/inde[*x]"},                                // no path_prefix
		map[string]any{"url": "s3://b", "path": "/work/inde[*x]", "path_prefix": "/work"},                    // no key
		map[string]any{"url": "https://x.org/run/work/ab", "path": "/work/inde[*x]", "path_prefix": "/work"}, // not s3
		map[string]any{"url": "s3://b/run/work/ab//", "path": "/work/inde[*x]", "path_prefix": "/work"},      // key ending in //
	}}

	grants := rewriteOutputs(task, &EndpointConfig{TESVersion: TES11, OptionalFileOutputs: true})

	want := map[int]Grant{
		0: {Write: true, Scope: ScopeTree, Key: "run/work/ab/index"},
		1: {Write: true, Scope: ScopeTree, Key: "run/work/ab/salmon_2.11.0"},
		2: {Write: true, Scope: ScopeTree, Key: "run/work/ab/out/sub"},
	}
	if !reflect.DeepEqual(grants, want) {
		t.Errorf("grants = %v, want %v", grants, want)
	}
	for i, o := range task["outputs"].([]any) {
		if got := o.(map[string]any)["path"]; i < 3 && got != []string{"/work/inde[*x]", "/work/salmon_2.11.[*0]", "/work/ou[t]/su[*b]"}[i] {
			t.Errorf("output %d path changed to %v", i, got)
		}
	}
	// the outputs without a grant above get the one for their URL's prefix
	for i := 3; i < 9; i++ {
		obj := task["outputs"].([]any)[i].(map[string]any)
		if g := entryGrant(obj, true); g.Scope != ScopePrefix {
			t.Errorf("output %d (%v): entry grant %+v, want the prefix", i, obj, g)
		}
	}
}

// Brace groups are expanded as before, ignoring brackets; the
// alternatives keep the grant for the keys below their URL.
func TestRewriteOutputsExactWildcardWithBraces(t *testing.T) {
	task := map[string]any{"outputs": []any{
		map[string]any{"url": "s3://b/run/work/ab", "path": "/work/{x,y}.tx[*t]", "path_prefix": "/work"},
	}}

	grants := rewriteOutputs(task, &EndpointConfig{TESVersion: TES11})

	if len(grants) != 0 {
		t.Errorf("grants = %v, want none", grants)
	}
	var paths []string
	for _, o := range task["outputs"].([]any) {
		paths = append(paths, o.(map[string]any)["path"].(string))
	}
	if want := []string{"/work/x.tx[*t]", "/work/y.tx[*t]"}; !slices.Equal(paths, want) {
		t.Errorf("paths = %q, want %q", paths, want)
	}
}
