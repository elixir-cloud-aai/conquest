package storagegw

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The capability is in the query, never in the path.
func TestCapabilityInQuery(t *testing.T) {
	gw, _, _ := newGateway(t, activeTask())

	for name, raw := range map[string]string{
		"entry":     gw.EntryURL("t1", "conquest", "run/work/ab/.command.sh", Grant{}),
		"prefix":    gw.EntryURL("t1", "conquest", "run/results/dir", Grant{Write: true, Scope: Prefix}),
		"task root": gw.TaskRoot("http://conquest.ns.svc", "t1"),
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		caps := u.Query()["cap"]
		if len(caps) != 1 || caps[0] == "" {
			t.Errorf("%s: %s has no cap parameter", name, raw)
			continue
		}
		mac := caps[0][strings.LastIndex(caps[0], ".")+1:]
		if strings.Contains(u.Path, mac) || strings.Contains(u.Path, gw.legacySign(gw.keys[0], "t1")) {
			t.Errorf("%s: secret material in the path of %s", name, raw)
		}
	}
	if got := gw.EntryURL("t1", "conquest", "run/a b/c", Grant{}); !strings.HasPrefix(got,
		"http://conquest.example.org:30794/storage/v1/t/t1/conquest/run/a%20b/c?cap=") {
		t.Errorf("entry URL = %s", got)
	}
}

// Each entry's capability reaches that entry, in its direction, only.
func TestEntryCapabilities(t *testing.T) {
	gw, _, h := newGateway(t, activeTask())
	fileIn := gw.EntryURL("t1", "conquest", "run/work/ab/.command.sh", Grant{})
	dirIn := gw.EntryURL("t1", "conquest", "run/bundle", Grant{Scope: Prefix})
	fileOut := gw.EntryURL("t1", "conquest", "run/work/ab/.exitcode", Grant{Write: true})
	globOut := gw.EntryURL("t1", "conquest", "run/work/ab", Grant{Write: true, Scope: Prefix})
	dirOut := gw.EntryURL("t1", "conquest", "run/results/dir", Grant{Write: true, Scope: Prefix})

	for _, tc := range []struct {
		name, method, url string
		want              int
	}{
		{"FILE input", http.MethodGet, fileIn, http.StatusTemporaryRedirect},
		{"FILE input, HEAD", http.MethodHead, fileIn, http.StatusTemporaryRedirect},
		{"FILE input, PUT", http.MethodPut, fileIn, http.StatusForbidden},
		{"FILE input, another input", http.MethodGet, withKey(t, fileIn, "conquest", "run/bundle/Snakefile"), http.StatusForbidden},
		{"FILE input, an output", http.MethodGet, withKey(t, fileIn, "conquest", "run/work/ab/.exitcode"), http.StatusForbidden},
		{"FILE input, below its key", http.MethodGet, objectBelow(fileIn, "x"), http.StatusForbidden},

		{"DIRECTORY input, below", http.MethodGet, objectBelow(dirIn, "Snakefile"), http.StatusTemporaryRedirect},
		{"DIRECTORY input, deeper", http.MethodGet, objectBelow(dirIn, "rules/a.smk"), http.StatusTemporaryRedirect},
		{"DIRECTORY input, the prefix itself", http.MethodGet, dirIn, http.StatusForbidden},
		{"DIRECTORY input, sibling prefix", http.MethodGet, withKey(t, dirIn, "conquest", "run/bundle-other/x"), http.StatusForbidden},
		{"DIRECTORY input, another input", http.MethodGet, withKey(t, dirIn, "conquest", "run/work/ab/.command.sh"), http.StatusForbidden},
		{"DIRECTORY input, PUT", http.MethodPut, objectBelow(dirIn, "Snakefile"), http.StatusForbidden},

		{"FILE output", http.MethodPut, fileOut, http.StatusTemporaryRedirect},
		{"FILE output, GET", http.MethodGet, fileOut, http.StatusForbidden},
		{"FILE output, HEAD", http.MethodHead, fileOut, http.StatusForbidden},
		{"FILE output, next to it", http.MethodPut, withKey(t, fileOut, "conquest", "run/work/ab/.command.sh"), http.StatusForbidden},
		{"FILE output, another output", http.MethodPut, withKey(t, fileOut, "conquest", "run/results/dir/a"), http.StatusForbidden},

		{"wildcard output, below", http.MethodPut, objectBelow(globOut, "report.html"), http.StatusTemporaryRedirect},
		{"wildcard output, GET", http.MethodGet, objectBelow(globOut, "report.html"), http.StatusForbidden},
		{"wildcard output, another output", http.MethodPut, withKey(t, globOut, "conquest", "run/results/dir/a"), http.StatusForbidden},

		{"DIRECTORY output, derived key", http.MethodPut, objectBelow(dirOut, "a/b c.txt"), http.StatusTemporaryRedirect},
		{"DIRECTORY output, next to it", http.MethodPut, withKey(t, dirOut, "conquest", "run/results/other.txt"), http.StatusForbidden},
		{"DIRECTORY output, an input", http.MethodPut, withKey(t, dirOut, "conquest", "run/bundle/Snakefile"), http.StatusForbidden},
		{"DIRECTORY output, GET", http.MethodGet, objectBelow(dirOut, "a"), http.StatusForbidden},
		{"DIRECTORY output, other bucket", http.MethodPut, withKey(t, dirOut, "elsewhere", "run/results/dir/a"), http.StatusForbidden},
	} {
		if rec := do(t, h, tc.method, tc.url); rec.Code != tc.want {
			t.Errorf("%s: %s %s: status = %d, want %d", tc.name, tc.method, tc.url, rec.Code, tc.want)
		}
	}
}

// An entry capability is still bounded by the task's request: Conquest
// issues none outside it, and one it issued by mistake reaches nothing.
func TestEntryCapabilityWithinRequest(t *testing.T) {
	gw, p, h := newGateway(t, activeTask())

	if rec := do(t, h, http.MethodGet, gw.EntryURL("t1", "conquest", "run/elsewhere/x", Grant{})); rec.Code != http.StatusForbidden {
		t.Errorf("read outside the request: status = %d, want 403", rec.Code)
	}
	if rec := do(t, h, http.MethodPut, objectBelow(gw.EntryURL("t1", "conquest", "run/elsewhere", Grant{Write: true, Scope: Prefix}), "y")); rec.Code != http.StatusForbidden {
		t.Errorf("write outside the request: status = %d, want 403", rec.Code)
	}
	if len(p.calls) != 0 {
		t.Errorf("presigned = %v", p.calls)
	}
}

// Tampered, unknown and malformed capabilities are refused as unknown tasks
// are (404).
func TestTamperedCapabilities(t *testing.T) {
	gw, p, h := newGateway(t, activeTask())
	good := gw.EntryURL("t1", "conquest", "run/work/ab/.command.sh", Grant{})
	base, query, _ := strings.Cut(good, "?")
	token := strings.TrimPrefix(query, "cap=")
	parts := strings.Split(token, ".")
	if len(parts) != 4 {
		t.Fatalf("token %q: want 4 parts", token)
	}
	kid, grant, obj, mac := parts[0], parts[1], parts[2], parts[3]
	b64 := base64.RawURLEncoding.EncodeToString
	join := func(p ...string) string { return base + "?cap=" + strings.Join(p, ".") }

	for name, u := range map[string]string{
		"no capability":           base,
		"empty capability":        base + "?cap=",
		"two capabilities":        good + "&cap=" + token,
		"unknown key ID":          join("other", grant, obj, mac),
		"grant changed to write":  join(kid, "w", obj, mac),
		"grant changed to task":   join(kid, "t", "", mac),
		"grant changed to prefix": join(kid, "rp", b64([]byte("conquest/run/")), mac),
		"object changed":          join(kid, grant, b64([]byte("conquest/run/bundle/Snakefile")), mac),
		"MAC changed":             join(kid, grant, obj, b64([]byte(strings.Repeat("x", 32)))),
		"MAC truncated":           join(kid, grant, obj, mac[:10]),
		"unknown grant":           join(kid, "x", obj, mac),
		"three parts":             join(kid, grant, mac),
		"object not base64":       join(kid, grant, "%%%", mac),
		"another task's":          strings.Replace(good, "/t/t1/", "/t/t2/", 1),
	} {
		if rec := do(t, h, http.MethodGet, u); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", name, rec.Code)
		}
	}
	if len(p.calls) != 0 {
		t.Errorf("presigned = %v", p.calls)
	}
}

// The path format before capabilities moved to the query (v1) works only
// with the transition setting.
func TestLegacyPathCapabilities(t *testing.T) {
	legacy := func(gw *Gateway, key string) string {
		return "http://conquest.example.org:30794" + RoutePrefix + "/t1/" + gw.legacySign(gw.keys[0], "t1") + "/conquest/" + key
	}

	gw, p, h := newGateway(t, activeTask())
	if rec := do(t, h, http.MethodGet, legacy(gw, "run/work/ab/.command.sh")); rec.Code != http.StatusNotFound {
		t.Errorf("transition setting off: status = %d, want 404", rec.Code)
	}
	if len(p.calls) != 0 {
		t.Errorf("presigned = %v", p.calls)
	}

	gw, _, h = newGatewayWith(t, activeTask(), Config{Secret: secret, LegacyURLs: true})
	for _, tc := range []struct {
		method, key string
		want        int
	}{
		// task-wide, from the stored request, as before
		{http.MethodGet, "run/work/ab/.command.sh", http.StatusTemporaryRedirect},
		{http.MethodGet, "run/bundle/Snakefile", http.StatusTemporaryRedirect},
		{http.MethodPut, "run/work/ab/.exitcode", http.StatusTemporaryRedirect},
		{http.MethodPut, "run/bundle/Snakefile", http.StatusForbidden},
	} {
		if rec := do(t, h, tc.method, legacy(gw, tc.key)); rec.Code != tc.want {
			t.Errorf("transition setting on: %s %s: status = %d, want %d", tc.method, tc.key, rec.Code, tc.want)
		}
	}
	forged := strings.Replace(legacy(gw, "run/work/ab/.command.sh"), "/t1/", "/t1/x", 1)
	if rec := do(t, h, http.MethodGet, forged); rec.Code != http.StatusNotFound {
		t.Errorf("forged legacy signature: status = %d", rec.Code)
	}
	// new URLs keep working next to the old ones
	if rec := do(t, h, http.MethodGet, gw.EntryURL("t1", "conquest", "run/work/ab/.command.sh", Grant{})); rec.Code != http.StatusTemporaryRedirect {
		t.Errorf("new URL with the transition setting: status = %d", rec.Code)
	}
}

// Capabilities name their key; those of the previous key work until the
// end of the overlap.
func TestKeyRotation(t *testing.T) {
	oldSecret := []byte(strings.Repeat("o", 32))
	oldGW, _, _ := newGatewayWith(t, activeTask(), Config{Secret: oldSecret, KeyID: "k1", LegacyURLs: true})
	issued := oldGW.EntryURL("t1", "conquest", "run/work/ab/.command.sh", Grant{})
	if !strings.Contains(issued, "?cap=k1.") {
		t.Fatalf("capability without its key ID: %s", issued)
	}
	legacy := "http://conquest.example.org:30794" + RoutePrefix + "/t1/" + oldGW.legacySign(oldGW.keys[0], "t1") + "/conquest/run/work/ab/.command.sh"

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	gw, _, h := newGatewayWith(t, activeTask(), Config{
		Secret: secret, KeyID: "k2", LegacyURLs: true,
		PreviousSecret: oldSecret, PreviousKeyID: "k1", PreviousUntil: now.Add(time.Hour),
	})
	if got := gw.EntryURL("t1", "conquest", "run/x", Grant{}); !strings.Contains(got, "?cap=k2.") {
		t.Errorf("new capabilities must use the current key: %s", got)
	}

	gw.now = func() time.Time { return now.Add(59 * time.Minute) }
	for name, u := range map[string]string{"previous key": issued, "previous key, legacy": legacy} {
		if rec := do(t, h, http.MethodGet, u); rec.Code != http.StatusTemporaryRedirect {
			t.Errorf("%s within the overlap: status = %d", name, rec.Code)
		}
	}
	gw.now = func() time.Time { return now.Add(time.Hour) } // the end itself
	for name, u := range map[string]string{"previous key": issued, "previous key, legacy": legacy} {
		if rec := do(t, h, http.MethodGet, u); rec.Code != http.StatusNotFound {
			t.Errorf("%s at the end of the overlap: status = %d, want 404", name, rec.Code)
		}
	}
	gw.now = func() time.Time { return now.Add(61 * time.Minute) }
	for name, u := range map[string]string{"previous key": issued, "previous key, legacy": legacy} {
		if rec := do(t, h, http.MethodGet, u); rec.Code != http.StatusNotFound {
			t.Errorf("%s after the overlap: status = %d, want 404", name, rec.Code)
		}
	}
	// without a previous key, the old capabilities are unknown
	_, _, h = newGatewayWith(t, activeTask(), Config{Secret: secret, KeyID: "k2"})
	if rec := do(t, h, http.MethodGet, issued); rec.Code != http.StatusNotFound {
		t.Errorf("unknown key: status = %d, want 404", rec.Code)
	}
	// a capability with the current key ID but signed with another secret
	forged := strings.Replace(issued, "?cap=k1.", "?cap=k2.", 1)
	if rec := do(t, h, http.MethodGet, forged); rec.Code != http.StatusNotFound {
		t.Errorf("wrong key under the current ID: status = %d, want 404", rec.Code)
	}
}

// Without a configured key ID, one is derived from the secret, so a new
// secret gets a new ID.
func TestDerivedKeyID(t *testing.T) {
	a, _, _ := newGatewayWith(t, activeTask(), Config{Secret: secret})
	b, _, _ := newGatewayWith(t, activeTask(), Config{Secret: []byte(strings.Repeat("t", 32))})
	again, _, _ := newGatewayWith(t, activeTask(), Config{Secret: secret})

	if a.keys[0].id == "" || a.keys[0].id == b.keys[0].id || a.keys[0].id != again.keys[0].id {
		t.Errorf("key IDs: %q, %q, %q", a.keys[0].id, b.keys[0].id, again.keys[0].id)
	}
	if strings.Contains(string(secret), a.keys[0].id) {
		t.Errorf("key ID %q reveals the secret", a.keys[0].id)
	}
}

// A FILE output that a remote server uploads below its directory's URL (a
// single-file wildcard) gets an exact capability for its object.
func TestEntryCapabilityForObjectBelowTheURL(t *testing.T) {
	gw, _, h := newGateway(t, activeTask())
	dirURL := gw.EntryURL("t1", "conquest", "run/work/ab", Grant{Write: true, Key: "run/work/ab/.exitcode"})

	if !strings.HasPrefix(dirURL, "http://conquest.example.org:30794/storage/v1/t/t1/conquest/run/work/ab?cap=") {
		t.Fatalf("URL = %s", dirURL)
	}
	if rec := do(t, h, http.MethodPut, objectBelow(dirURL, ".exitcode")); rec.Code != http.StatusTemporaryRedirect {
		t.Errorf("the object: status = %d", rec.Code)
	}
	for _, rel := range []string{"report.html", ".exitcode2", "sub/.exitcode"} {
		if rec := do(t, h, http.MethodPut, objectBelow(dirURL, rel)); rec.Code != http.StatusForbidden {
			t.Errorf("%s: status = %d, want 403", rel, rec.Code)
		}
	}
}

// Nextflow's control files output (.command.*) reaches keys in its
// directory whose names start with ".command.", nothing else.
func TestEntryCapabilityNamePrefix(t *testing.T) {
	gw, _, h := newGateway(t, activeTask())
	dirURL := gw.EntryURL("t1", "conquest", "run/work/ab", Grant{Write: true, Scope: NamePrefix, Key: "run/work/ab/.command."})

	for rel, want := range map[string]int{
		".command.env":   http.StatusTemporaryRedirect,
		".command.trace": http.StatusTemporaryRedirect,
		".command.":      http.StatusForbidden, // the prefix itself
		".exitcode":      http.StatusForbidden,
		"report.html":    http.StatusForbidden,
		".command.x/y":   http.StatusForbidden, // below, not in, the directory
	} {
		if rec := do(t, h, http.MethodPut, objectBelow(dirURL, rel)); rec.Code != want {
			t.Errorf("PUT %s: status = %d, want %d", rel, rec.Code, want)
		}
	}
	if rec := do(t, h, http.MethodGet, objectBelow(dirURL, ".command.env")); rec.Code != http.StatusForbidden {
		t.Errorf("GET: status = %d, want 403", rec.Code)
	}
}

// A FILE entry whose key ends in "/" gets a capability that works.
func TestEntryCapabilityKeyWithTrailingSlash(t *testing.T) {
	task := activeTask()
	task.TaskRequestPayload = []byte(`{"outputs": [{"url": "s3://conquest/run/out/", "path": "/work/out", "type": "FILE"}]}`)
	gw, _, h := newGateway(t, task)

	if rec := do(t, h, http.MethodPut, gw.EntryURL("t1", "conquest", "run/out/", Grant{Write: true})); rec.Code != http.StatusTemporaryRedirect {
		t.Errorf("status = %d", rec.Code)
	}
}

// Correctly signed tokens of shapes Conquest never issues are refused as
// forged ones are; name-prefix grants also work for reads.
func TestUnissuedTokenShapes(t *testing.T) {
	gw, p, h := newGateway(t, activeTask())
	base := "http://conquest.example.org:30794" + RoutePrefix + "/t1/conquest/run/bundle/Snakefile?cap="
	for name, tok := range map[string]string{
		"name prefix ending in /": gw.token("t1", grantReadNamePrefix, "conquest/run/bundle/"),
		"prefix without /":        gw.token("t1", grantReadPrefix, "conquest/run/bundle"),
		"task grant with object":  gw.token("t1", grantTask, "conquest/run/"),
	} {
		if rec := do(t, h, http.MethodGet, base+tok); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", name, rec.Code)
		}
	}
	if len(p.calls) != 0 {
		t.Errorf("presigned = %v", p.calls)
	}

	read := gw.EntryURL("t1", "conquest", "run/bundle", Grant{Scope: NamePrefix, Key: "run/bundle/Snake"})
	if rec := do(t, h, http.MethodGet, objectBelow(read, "Snakefile")); rec.Code != http.StatusTemporaryRedirect {
		t.Errorf("read name prefix: status = %d", rec.Code)
	}
	if rec := do(t, h, http.MethodPut, objectBelow(read, "Snakefile")); rec.Code != http.StatusForbidden {
		t.Errorf("PUT with a read name prefix: status = %d, want 403", rec.Code)
	}
}

// An unknown scope is a programming error, never a narrower or wider grant.
func TestEntryURLUnknownScope(t *testing.T) {
	gw, _, _ := newGateway(t, activeTask())
	defer func() {
		if recover() == nil {
			t.Error("want a panic")
		}
	}()
	gw.EntryURL("t1", "conquest", "run/x", Grant{Scope: Scope(99)})
}

// An exact wildcard output (nf-ga4gh's `inde[*x]` on the work dir's URL)
// gets a Tree capability: its name as a file, or the keys below it as a
// directory; nothing else in the work dir.
func TestEntryCapabilityTree(t *testing.T) {
	task := activeTask()
	task.TaskRequestPayload = []byte(`{"outputs": [
		{"url": "s3://conquest/run/work/ab", "path": "/work/inde[*x]", "path_prefix": "/work"}
	]}`)
	gw, _, h := newGateway(t, task)
	dirURL := gw.EntryURL("t1", "conquest", "run/work/ab", Grant{Write: true, Scope: Tree, Key: "run/work/ab/index"})

	if !strings.HasPrefix(dirURL, "http://conquest.example.org:30794/storage/v1/t/t1/conquest/run/work/ab?cap=") {
		t.Fatalf("URL = %s", dirURL)
	}
	for rel, want := range map[string]int{
		"index":          http.StatusTemporaryRedirect, // a file
		"index/a":        http.StatusTemporaryRedirect, // a directory
		"index/sub/file": http.StatusTemporaryRedirect,
		"index2":         http.StatusForbidden,
		"index.bak":      http.StatusForbidden,
		"inde":           http.StatusForbidden,
		"inde*":          http.StatusForbidden, // the class matches a literal * too
		"report.html":    http.StatusForbidden,
		".exitcode":      http.StatusForbidden,
		"other/index":    http.StatusForbidden,
	} {
		if rec := do(t, h, http.MethodPut, objectBelow(dirURL, rel)); rec.Code != want {
			t.Errorf("PUT %s: status = %d, want %d", rel, rec.Code, want)
		}
	}
	if rec := do(t, h, http.MethodPut, dirURL); rec.Code != http.StatusForbidden {
		t.Errorf("PUT of the work dir itself: status = %d, want 403", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, objectBelow(dirURL, "index")); rec.Code != http.StatusForbidden {
		t.Errorf("GET: status = %d, want 403", rec.Code)
	}
	if rec := do(t, h, http.MethodPut, withKey(t, dirURL, "conquest", "run/work/abc/index")); rec.Code != http.StatusForbidden {
		t.Errorf("PUT in a sibling work dir: status = %d, want 403", rec.Code)
	}
}

// Correctly signed Tree tokens of shapes Conquest never issues are refused
// as forged ones are.
func TestUnissuedTreeTokenShapes(t *testing.T) {
	gw, p, h := newGateway(t, activeTask())
	base := "http://conquest.example.org:30794" + RoutePrefix + "/t1/conquest/run/work/ab/index?cap="
	for name, tok := range map[string]string{
		"tree ending in /": gw.token("t1", grantWriteTree, "conquest/run/work/ab/"),
		"tree of a bucket": gw.token("t1", grantWriteTree, "conquest"),
		"empty tree":       gw.token("t1", grantWriteTree, ""),
	} {
		if rec := do(t, h, http.MethodPut, base+tok); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", name, rec.Code)
		}
	}
	if len(p.calls) != 0 {
		t.Errorf("presigned = %v", p.calls)
	}
}
