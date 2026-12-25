// Package deploy holds render tests of the Helm chart. They run helm
// template and skip without helm, except in CI (CI=true), where a missing
// helm fails them.
package deploy

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/anuragxxd/conquest/internal/backend/routing"
)

// object is one rendered manifest.
type object map[string]any

func (o object) kind() string { return str(o["kind"]) }

func (o object) name() string { return str(get(o, "metadata", "name")) }

func str(v any) string {
	s, _ := v.(string)
	return s
}

// get walks nested maps.
func get(v any, path ...string) any {
	if o, ok := v.(object); ok {
		v = map[string]any(o)
	}
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

// render runs helm template on the chart with the --set values given.
func render(t *testing.T, sets ...string) ([]object, error) {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatal("helm is required in CI")
		}
		t.Skip("helm not found")
	}
	args := []string{"template", "t", "charts/conquest", "--namespace", "conquest"}
	for _, s := range sets {
		// "string:" sets a string value (--set-string)
		if v, ok := strings.CutPrefix(s, "string:"); ok {
			args = append(args, "--set-string", v)
			continue
		}
		args = append(args, "--set", s)
	}
	cmd := exec.Command(helm, args...)
	home := t.TempDir()
	cmd.Env = append(os.Environ(), "HELM_CACHE_HOME="+home, "HELM_CONFIG_HOME="+home, "HELM_DATA_HOME="+home)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, &renderError{stderr.String()}
	}
	var objs []object
	for _, doc := range strings.Split(stdout.String(), "\n---") {
		var o object
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatalf("parse rendered manifest: %v\n%s", err, doc)
		}
		if o != nil {
			objs = append(objs, o)
		}
	}
	return objs, nil
}

type renderError struct{ msg string }

func (e *renderError) Error() string { return e.msg }

func mustRender(t *testing.T, sets ...string) []object {
	t.Helper()
	objs, err := render(t, sets...)
	if err != nil {
		t.Fatalf("helm template: %v", err)
	}
	return objs
}

func find(objs []object, kind, name string) object {
	for _, o := range objs {
		if o.kind() == kind && (name == "" || o.name() == name) {
			return o
		}
	}
	return nil
}

// serverEnv returns the env of the server container (value only).
func serverEnv(t *testing.T, objs []object) map[string]string {
	t.Helper()
	dep := find(objs, "Deployment", "")
	if dep == nil {
		t.Fatal("no Deployment")
	}
	containers, _ := get(dep, "spec", "template", "spec", "containers").([]any)
	env := map[string]string{}
	for _, c := range containers {
		if str(get(c, "name")) != "conquest" {
			continue
		}
		list, _ := get(c, "env").([]any)
		for _, e := range list {
			env[str(get(e, "name"))] = str(get(e, "value"))
		}
		return env
	}
	t.Fatal("no conquest container")
	return nil
}

// roleRules returns the chart Role's rules as "group/resource:verbs".
func roleRules(t *testing.T, objs []object) []string {
	t.Helper()
	role := find(objs, "Role", "")
	if role == nil {
		t.Fatal("no Role")
	}
	var out []string
	rules, _ := role["rules"].([]any)
	for _, r := range rules {
		var groups, resources, verbs []string
		for _, g := range get(r, "apiGroups").([]any) {
			groups = append(groups, str(g))
		}
		for _, g := range get(r, "resources").([]any) {
			resources = append(resources, str(g))
		}
		for _, g := range get(r, "verbs").([]any) {
			verbs = append(verbs, str(g))
		}
		for _, g := range groups {
			for _, res := range resources {
				out = append(out, g+"/"+res+":"+strings.Join(verbs, ","))
			}
		}
	}
	return out
}

func TestChart_PodsRunAsTheirOwnServiceAccount(t *testing.T) {
	objs := mustRender(t)
	dep := find(objs, "Deployment", "")
	serverSA := str(get(dep, "spec", "template", "spec", "serviceAccountName"))
	podSA := serverEnv(t, objs)["CONQUEST_SERVICE_ACCOUNT"]
	if podSA == "" || podSA == serverSA {
		t.Fatalf("CONQUEST_SERVICE_ACCOUNT = %q, server runs as %q: pods need their own account", podSA, serverSA)
	}
	sa := find(objs, "ServiceAccount", podSA)
	if sa == nil {
		t.Fatalf("ServiceAccount %s not created", podSA)
	}
	if v, ok := sa["automountServiceAccountToken"].(bool); !ok || v {
		t.Errorf("ServiceAccount %s: automountServiceAccountToken = %v, want false", podSA, sa["automountServiceAccountToken"])
	}
	for _, o := range objs {
		if o.kind() != "RoleBinding" && o.kind() != "ClusterRoleBinding" {
			continue
		}
		subjects, _ := o["subjects"].([]any)
		for _, s := range subjects {
			if str(get(s, "name")) == podSA {
				t.Errorf("%s %s binds the pods' ServiceAccount", o.kind(), o.name())
			}
		}
	}
}

func TestChart_PodServiceAccountSettings(t *testing.T) {
	objs := mustRender(t, "conquest.podServiceAccount.name=workflows")
	if got := serverEnv(t, objs)["CONQUEST_SERVICE_ACCOUNT"]; got != "workflows" {
		t.Errorf("CONQUEST_SERVICE_ACCOUNT = %q, want workflows", got)
	}
	if find(objs, "ServiceAccount", "workflows") == nil {
		t.Error("named pod ServiceAccount not created")
	}

	objs = mustRender(t, "conquest.podServiceAccount.create=false", "conquest.podServiceAccount.name=existing")
	if got := serverEnv(t, objs)["CONQUEST_SERVICE_ACCOUNT"]; got != "existing" {
		t.Errorf("CONQUEST_SERVICE_ACCOUNT = %q, want existing", got)
	}
	if find(objs, "ServiceAccount", "existing") != nil {
		t.Error("ServiceAccount created with create=false")
	}

	// an explicit env value wins, as before
	objs = mustRender(t, "conquest.env.CONQUEST_SERVICE_ACCOUNT=custom")
	env := serverEnv(t, objs)
	if env["CONQUEST_SERVICE_ACCOUNT"] != "custom" {
		t.Errorf("CONQUEST_SERVICE_ACCOUNT = %q, want custom", env["CONQUEST_SERVICE_ACCOUNT"])
	}

	// an upgrade with the old default (the server's account) kept in the
	// values fails to render, whatever the run bucket mode
	for _, sets := range [][]string{
		{"conquest.env.CONQUEST_SERVICE_ACCOUNT=conquest"},
		{"conquest.env.CONQUEST_SERVICE_ACCOUNT= conquest "},
		{"conquest.env.CONQUEST_SERVICE_ACCOUNT=conquest", "storageIsolation.enabled=true",
			"storageIsolation.runBuckets=obc", "storageIsolation.obc.storageClassName=sc"},
	} {
		if _, err := render(t, sets...); err == nil || !strings.Contains(err.Error(), "CONQUEST_SERVICE_ACCOUNT") {
			t.Errorf("%v: render = %v, want an error", sets, err)
		}
	}

	// no account created and none named: the namespace's default
	objs = mustRender(t, "conquest.podServiceAccount.create=false")
	if got := serverEnv(t, objs)["CONQUEST_SERVICE_ACCOUNT"]; got != "default" {
		t.Errorf("CONQUEST_SERVICE_ACCOUNT = %q, want default", got)
	}

	// the pods' account can't be the server's
	if _, err := render(t, "conquest.podServiceAccount.name=conquest"); err == nil || !strings.Contains(err.Error(), "podServiceAccount") {
		t.Errorf("pod account named as the server's: render = %v, want an error", err)
	}
}

func TestChart_SharedRunBucketsNeedNoExtraRights(t *testing.T) {
	objs := mustRender(t)
	env := serverEnv(t, objs)
	if env["CONQUEST_RUN_BUCKETS"] != "shared" {
		t.Errorf("CONQUEST_RUN_BUCKETS = %q, want shared", env["CONQUEST_RUN_BUCKETS"])
	}
	for k := range env {
		if strings.HasPrefix(k, "CONQUEST_RUN_BUCKETS_OBC_") {
			t.Errorf("%s set with shared", k)
		}
	}
	for _, r := range roleRules(t, objs) {
		if strings.Contains(r, "objectbucketclaims") || strings.Contains(r, "/secrets") || strings.Contains(r, "/configmaps") {
			t.Errorf("Role rule %s with shared", r)
		}
	}
}

func TestChart_OBCRunBuckets(t *testing.T) {
	objs := mustRender(t,
		"storageIsolation.enabled=true",
		"storageIsolation.runBuckets=obc",
		"storageIsolation.obc.storageClassName=object-bucket",
		"storageIsolation.obc.maxSize=10Gi",
		"storageIsolation.obc.maxObjects=100000",
		"storageIsolation.obc.bindTimeout=15s",
	)
	env := serverEnv(t, objs)
	for k, want := range map[string]string{
		"CONQUEST_RUN_BUCKETS":                   "obc",
		"CONQUEST_RUN_BUCKETS_OBC_STORAGE_CLASS": "object-bucket",
		"CONQUEST_RUN_BUCKETS_OBC_MAX_SIZE":      "10Gi",
		"CONQUEST_RUN_BUCKETS_OBC_MAX_OBJECTS":   "100000",
		"CONQUEST_RUN_BUCKETS_OBC_BIND_TIMEOUT":  "15s",
	} {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}
	rules := roleRules(t, objs)
	for _, want := range []string{
		// list: the run retention's sweep for claims without a run
		"objectbucket.io/objectbucketclaims:create,get,list,delete",
		"/secrets:get",
		"/configmaps:get",
	} {
		if !slices.Contains(rules, want) {
			t.Errorf("Role lacks %s; rules: %v", want, rules)
		}
	}

	// optional settings stay unset
	env = serverEnv(t, mustRender(t,
		"storageIsolation.enabled=true",
		"storageIsolation.runBuckets=obc",
		"storageIsolation.obc.storageClassName=object-bucket",
	))
	for _, k := range []string{"CONQUEST_RUN_BUCKETS_OBC_MAX_SIZE", "CONQUEST_RUN_BUCKETS_OBC_MAX_OBJECTS", "CONQUEST_RUN_BUCKETS_OBC_BIND_TIMEOUT"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s set without a value", k)
		}
	}
}

func TestChart_RunRetentionIsOffByDefault(t *testing.T) {
	env := serverEnv(t, mustRender(t))
	if v, ok := env["CONQUEST_RUN_RETENTION"]; ok {
		t.Errorf("CONQUEST_RUN_RETENTION = %q by default, want unset (off)", v)
	}
}

func TestChart_RunRetention(t *testing.T) {
	env := serverEnv(t, mustRender(t, "runRetention=720h"))
	if env["CONQUEST_RUN_RETENTION"] != "720h" {
		t.Errorf("CONQUEST_RUN_RETENTION = %q, want 720h", env["CONQUEST_RUN_RETENTION"])
	}
}

func TestChart_OBCRunBucketsRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		sets []string
		want string
	}{
		"no isolation":     {[]string{"storageIsolation.runBuckets=obc", "storageIsolation.obc.storageClassName=sc"}, "storageIsolation.enabled"},
		"no storage class": {[]string{"storageIsolation.enabled=true", "storageIsolation.runBuckets=obc"}, "storageClassName"},
		"objectfs": {[]string{"storageIsolation.enabled=true", "storageIsolation.runBuckets=obc",
			"storageIsolation.obc.storageClassName=sc", "conquest.workspace.mode=objectfs"}, "objectfs"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := render(t, tc.sets...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("render = %v, want an error naming %s", err, tc.want)
			}
		})
	}
}

// Run files (CONQUEST_RUN_FILES) are on by default; runFiles.enabled false
// turns them off, and runFiles.publicURL sets their base URL.
func TestChart_RunFiles(t *testing.T) {
	env := serverEnv(t, mustRender(t))
	if v, ok := env["CONQUEST_RUN_FILES"]; ok && v != "true" {
		t.Errorf("default CONQUEST_RUN_FILES = %q, want unset or true", v)
	}
	if v, ok := env["CONQUEST_PUBLIC_URL"]; ok {
		t.Errorf("default CONQUEST_PUBLIC_URL = %q, want unset", v)
	}
	env = serverEnv(t, mustRender(t, "runFiles.enabled=false", "runFiles.publicURL=https://conquest.example.org"))
	if env["CONQUEST_RUN_FILES"] != "false" || env["CONQUEST_PUBLIC_URL"] != "https://conquest.example.org" {
		t.Errorf("CONQUEST_RUN_FILES = %q, CONQUEST_PUBLIC_URL = %q", env["CONQUEST_RUN_FILES"], env["CONQUEST_PUBLIC_URL"])
	}
}

// runFiles.urlExpiry sets CONQUEST_RUN_FILES_URL_EXPIRY; unset by default.
func TestChart_RunFilesURLExpiry(t *testing.T) {
	if v, ok := serverEnv(t, mustRender(t))["CONQUEST_RUN_FILES_URL_EXPIRY"]; ok {
		t.Errorf("default CONQUEST_RUN_FILES_URL_EXPIRY = %q, want unset", v)
	}
	env := serverEnv(t, mustRender(t, "runFiles.urlExpiry=2m"))
	if env["CONQUEST_RUN_FILES_URL_EXPIRY"] != "2m" {
		t.Errorf("CONQUEST_RUN_FILES_URL_EXPIRY = %q, want 2m", env["CONQUEST_RUN_FILES_URL_EXPIRY"])
	}
}

// runFiles.inlineMaxBytes sets CONQUEST_RUN_FILES_INLINE_MAX_BYTES; unset by
// default.
func TestChart_RunFilesInlineMaxBytes(t *testing.T) {
	if v, ok := serverEnv(t, mustRender(t))["CONQUEST_RUN_FILES_INLINE_MAX_BYTES"]; ok {
		t.Errorf("default CONQUEST_RUN_FILES_INLINE_MAX_BYTES = %q, want unset", v)
	}
	env := serverEnv(t, mustRender(t, "runFiles.inlineMaxBytes=1048576"))
	if env["CONQUEST_RUN_FILES_INLINE_MAX_BYTES"] != "1048576" {
		t.Errorf("CONQUEST_RUN_FILES_INLINE_MAX_BYTES = %q, want 1048576", env["CONQUEST_RUN_FILES_INLINE_MAX_BYTES"])
	}
}

// runFiles.enabled given as the string "false" (e.g. --set-string) turns run
// files off too.
func TestChart_RunFilesOffAsString(t *testing.T) {
	if v := serverEnv(t, mustRender(t, "string:runFiles.enabled=false"))["CONQUEST_RUN_FILES"]; v != "false" {
		t.Errorf("CONQUEST_RUN_FILES = %q, want false", v)
	}
}

// repository strips the tag and digest from an image reference.
func repository(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref
}

// Remote TES servers stage task files as their own user (often root), so
// Snakemake tasks need the root task image, not the UID 1000 runner image
// (elixir-cloud-aai/generic-issues#196).
func TestChart_SnakemakeTasksUseTheTaskImage(t *testing.T) {
	env := serverEnv(t, mustRender(t))
	runner, task := env["CONQUEST_SNAKEMAKE_RUNNER_IMAGE"], env["CONQUEST_SNAKEMAKE_TASK_IMAGE"]
	if runner == "" || task == "" {
		t.Fatalf("runner image %q, task image %q: want both set", runner, task)
	}
	if repository(task) == repository(runner) {
		t.Errorf("task image %q is the runner image %q", task, runner)
	}
	if !strings.HasSuffix(repository(task), "-task") {
		t.Errorf("task image %q is not a -task image", task)
	}
	// Per-version task images (CONQUEST_SNAKEMAKE_TASK_IMAGES): every
	// default entry must be a -task image.
	if v := env["CONQUEST_SNAKEMAKE_TASK_IMAGES"]; v != "" {
		var images map[string]string
		if err := json.Unmarshal([]byte(v), &images); err != nil {
			t.Fatalf("CONQUEST_SNAKEMAKE_TASK_IMAGES = %s: %v", v, err)
		}
		for version, image := range images {
			if !strings.HasSuffix(repository(image), "-task") {
				t.Errorf("task image %q of Snakemake %s is not a -task image", image, version)
			}
		}
	}
}

// taskProvenance.enabled sets CONQUEST_TASK_PROVENANCE, taskUsage.enabled
// CONQUEST_TASK_USAGE; on by default, off also when given as the string
// "false".
func TestChart_TaskRecords(t *testing.T) {
	for value, env := range map[string]string{
		"taskProvenance.enabled": "CONQUEST_TASK_PROVENANCE",
		"taskUsage.enabled":      "CONQUEST_TASK_USAGE",
	} {
		if v := serverEnv(t, mustRender(t))[env]; v != "true" {
			t.Errorf("default %s = %q, want true", env, v)
		}
		for _, set := range []string{value + "=false", "string:" + value + "=false"} {
			if v := serverEnv(t, mustRender(t, set))[env]; v != "false" {
				t.Errorf("%s: %s = %q, want false", set, env, v)
			}
		}
	}
}

// nextflow.co2footprint.enabled sets CONQUEST_NEXTFLOW_CO2FOOTPRINT; off
// by default, on only when given as true.
func TestChart_NextflowCO2Footprint(t *testing.T) {
	if v := serverEnv(t, mustRender(t))["CONQUEST_NEXTFLOW_CO2FOOTPRINT"]; v != "false" {
		t.Errorf("default CONQUEST_NEXTFLOW_CO2FOOTPRINT = %q, want false", v)
	}
	for set, want := range map[string]string{
		"nextflow.co2footprint.enabled=true":         "true",
		"string:nextflow.co2footprint.enabled=true":  "true",
		"nextflow.co2footprint.enabled=false":        "false",
		"string:nextflow.co2footprint.enabled=false": "false",
	} {
		if v := serverEnv(t, mustRender(t, set))["CONQUEST_NEXTFLOW_CO2FOOTPRINT"]; v != want {
			t.Errorf("%s: CONQUEST_NEXTFLOW_CO2FOOTPRINT = %q, want %q", set, v, want)
		}
	}
}

// nextflow.co2footprint.presets sets CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS
// (JSON); unset without presets.
func TestChart_NextflowCO2Presets(t *testing.T) {
	if v, ok := serverEnv(t, mustRender(t))["CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS"]; ok {
		t.Errorf("default CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS = %q, want unset", v)
	}
	v := serverEnv(t, mustRender(t,
		"nextflow.co2footprint.enabled=true",
		"nextflow.co2footprint.presets.tesk-fi.location=FI",
		"nextflow.co2footprint.presets.tesk-fi.pue=1.4",
		"nextflow.co2footprint.presets.tesk-fi.machineType=compute cluster",
	))["CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS"]
	if v != `{"tesk-fi":{"location":"FI","machineType":"compute cluster","pue":1.4}}` {
		t.Errorf("CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS = %q", v)
	}
	v = serverEnv(t, mustRender(t,
		"nextflow.co2footprint.presets.site-b.location=DE",
		"nextflow.co2footprint.presets.site-b.pue=1",
		"nextflow.co2footprint.presets.site-b.machineType=cloud",
	))["CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS"]
	if v != `{"site-b":{"location":"DE","machineType":"cloud","pue":1}}` {
		t.Errorf("integer PUE: CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS = %q", v)
	}
	// toJson can't write NaN or Inf: the chart fails instead of starting
	// the server without presets
	for _, pue := range []string{"NaN", "Inf"} {
		if _, err := render(t,
			"nextflow.co2footprint.enabled=true",
			"nextflow.co2footprint.presets.a.location=FI",
			"nextflow.co2footprint.presets.a.pue="+pue,
			"nextflow.co2footprint.presets.a.machineType=cloud",
		); err == nil || !strings.Contains(err.Error(), "nextflow.co2footprint.presets") {
			t.Errorf("pue %s: err %v, want the chart to fail", pue, err)
		}
	}
}

// runLog.interval sets CONQUEST_RUN_LOG_INTERVAL; unset by default
// (the server's default, 30s).
func TestChart_RunLogInterval(t *testing.T) {
	if v, ok := serverEnv(t, mustRender(t))["CONQUEST_RUN_LOG_INTERVAL"]; ok {
		t.Errorf("default CONQUEST_RUN_LOG_INTERVAL = %q, want unset", v)
	}
	for set, want := range map[string]string{
		"runLog.interval=10s":      "10s",
		"runLog.interval=0":        "0", // an int: off, not the default
		"string:runLog.interval=0": "0",
	} {
		if v := serverEnv(t, mustRender(t, set))["CONQUEST_RUN_LOG_INTERVAL"]; v != want {
			t.Errorf("%s: CONQUEST_RUN_LOG_INTERVAL = %q, want %q", set, v, want)
		}
	}
}

// taskLogs.enabled sets CONQUEST_TASK_LOGS; on by default, off
// also when given as the string "false".
func TestChart_TaskLogs(t *testing.T) {
	if v, ok := serverEnv(t, mustRender(t))["CONQUEST_TASK_LOGS"]; ok && v != "true" {
		t.Errorf("default CONQUEST_TASK_LOGS = %q, want unset or true", v)
	}
	for _, set := range []string{"taskLogs.enabled=false", "string:taskLogs.enabled=false"} {
		if v := serverEnv(t, mustRender(t, set))["CONQUEST_TASK_LOGS"]; v != "false" {
			t.Errorf("%s: CONQUEST_TASK_LOGS = %q, want false", set, v)
		}
	}
}

// An endpoint's forward_run_tags reaches the federation config as a
// setting Conquest accepts; the chart's default config forwards none.
func TestChart_FederationForwardRunTags(t *testing.T) {
	load := func(objs []object) *routing.Config {
		t.Helper()
		sec := find(objs, "Secret", "conquest-federation")
		if sec == nil {
			t.Fatal("no federation Secret")
		}
		file := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(file, []byte(str(get(sec, "stringData", "config.yaml"))), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := routing.LoadConfig(file)
		if err != nil {
			t.Fatalf("federation config: %v", err)
		}
		return cfg
	}

	if cfg := load(mustRender(t, "federation.enabled=true")); len(cfg.Endpoints) != 0 {
		t.Errorf("default endpoints = %+v, want none", cfg.Endpoints)
	}
	cfg := load(mustRender(t,
		"federation.enabled=true",
		"federation.config.endpoints[0].name=gateway",
		"federation.config.endpoints[0].url=https://gateway.example.org/ga4gh/tes/v1",
		"federation.config.endpoints[0].forward_run_tags[0]=gateway.pipeline",
	))
	if len(cfg.Endpoints) != 1 || !slices.Equal(cfg.Endpoints[0].ForwardRunTags, []string{"gateway.pipeline"}) {
		t.Errorf("endpoints = %+v, want gateway forwarding gateway.pipeline", cfg.Endpoints)
	}
}

// serverEnvSecret returns the Secret name and key an env var of the server
// container reads, or "" if it reads none.
func serverEnvSecret(t *testing.T, objs []object, name string) (string, string) {
	t.Helper()
	dep := find(objs, "Deployment", "")
	containers, _ := get(dep, "spec", "template", "spec", "containers").([]any)
	for _, c := range containers {
		if str(get(c, "name")) != "conquest" {
			continue
		}
		list, _ := get(c, "env").([]any)
		for _, e := range list {
			if str(get(e, "name")) == name {
				return str(get(e, "valueFrom", "secretKeyRef", "name")), str(get(e, "valueFrom", "secretKeyRef", "key"))
			}
		}
	}
	return "", ""
}

// The storage gateway accepts legacy URLs by default during the transition;
// key rotation settings are unset unless given.
func TestChart_StorageGatewayKeys(t *testing.T) {
	gateway := []string{"storageGateway.enabled=true", "storageGateway.publicURL=https://conquest.example.org"}
	objs := mustRender(t, gateway...)
	env := serverEnv(t, objs)
	if v, ok := env["CONQUEST_STORAGE_GATEWAY_LEGACY_URLS"]; ok && v != "true" {
		t.Errorf("default CONQUEST_STORAGE_GATEWAY_LEGACY_URLS = %q, want unset or true", v)
	}
	for _, k := range []string{"CONQUEST_STORAGE_GATEWAY_KEY_ID", "CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET",
		"CONQUEST_STORAGE_GATEWAY_PREVIOUS_KEY_ID", "CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s set by default", k)
		}
	}

	objs = mustRender(t, append(gateway,
		"storageGateway.legacyURLs=false",
		"storageGateway.keyID=k2",
		"storageGateway.previousSecret.existingSecret=gateway-old",
		"storageGateway.previousSecret.keyID=k1",
		"storageGateway.previousSecret.until=2026-12-15T12:00:00Z",
	)...)
	env = serverEnv(t, objs)
	if env["CONQUEST_STORAGE_GATEWAY_LEGACY_URLS"] != "false" || env["CONQUEST_STORAGE_GATEWAY_KEY_ID"] != "k2" ||
		env["CONQUEST_STORAGE_GATEWAY_PREVIOUS_KEY_ID"] != "k1" ||
		env["CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL"] != "2026-12-15T12:00:00Z" {
		t.Errorf("env = %v", env)
	}
	if name, key := serverEnvSecret(t, objs, "CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET"); name != "gateway-old" || key != "secret" {
		t.Errorf("previous secret from %q/%q, want gateway-old/secret", name, key)
	}

	if _, err := render(t, append(gateway, "storageGateway.previousSecret.existingSecret=gateway-old")...); err == nil {
		t.Error("previous secret without until: want a render error")
	}
	for _, set := range []string{"storageGateway.previousSecret.until=2026-12-15T12:00:00Z", "storageGateway.previousSecret.keyID=k1"} {
		if _, err := render(t, append(gateway, set)...); err == nil {
			t.Errorf("%s without the previous secret: want a render error", set)
		}
	}
}

// storageGateway.presignExpiry, .grace and .maxLifetime set the gateway's
// lifetimes, with storage isolation too; unset by default (the server's
// defaults apply).
func TestChart_StorageGatewayLifetimes(t *testing.T) {
	keys := []string{"CONQUEST_STORAGE_GATEWAY_PRESIGN_EXPIRY", "CONQUEST_STORAGE_GATEWAY_GRACE", "CONQUEST_STORAGE_GATEWAY_MAX_LIFETIME"}
	gateway := []string{"storageGateway.enabled=true", "storageGateway.publicURL=https://conquest.example.org"}
	env := serverEnv(t, mustRender(t, gateway...))
	for _, k := range keys {
		if v, ok := env[k]; ok {
			t.Errorf("default %s = %q, want unset", k, v)
		}
	}
	lifetimes := []string{"storageGateway.presignExpiry=2m", "storageGateway.grace=30m", "storageGateway.maxLifetime=336h"}
	for name, sets := range map[string][]string{
		"gateway":   append(slices.Clone(gateway), lifetimes...),
		"isolation": append([]string{"storageIsolation.enabled=true"}, lifetimes...),
	} {
		env = serverEnv(t, mustRender(t, sets...))
		if env[keys[0]] != "2m" || env[keys[1]] != "30m" || env[keys[2]] != "336h" {
			t.Errorf("%s: %s = %q, %s = %q, %s = %q", name, keys[0], env[keys[0]], keys[1], env[keys[1]], keys[2], env[keys[2]])
		}
	}
	// a numeric 0 reaches the server, which refuses it, instead of
	// silently meaning the default
	env = serverEnv(t, mustRender(t, append(slices.Clone(gateway),
		"storageGateway.presignExpiry=0", "storageGateway.grace=0", "storageGateway.maxLifetime=0")...))
	for _, k := range keys {
		if env[k] != "0" {
			t.Errorf("%s = %q with a numeric 0, want \"0\"", k, env[k])
		}
	}
}
