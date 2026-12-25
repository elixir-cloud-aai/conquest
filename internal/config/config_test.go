package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoad_ParsesRunnerImageMapAndPullSecrets(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_NEXTFLOW_RUNNER_IMAGES", `{"25.04.3":"example.com/runner:25.04.3"}`)
	t.Setenv("CONQUEST_WDL_RUNNER_IMAGES", `{"1.12.1":"example.com/wdl-runner:1.12.1"}`)
	t.Setenv("CONQUEST_WDL_ALLOW_EXTERNAL_IMPORTS", "true")
	t.Setenv("CONQUEST_TASK_REJECT_ON_MAX_VIOLATION", "true")
	t.Setenv("CONQUEST_IMAGE_PULL_SECRETS", "primary, mirror ")
	t.Setenv("CONQUEST_RECONCILER_INTERVAL", "11s")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cfg.NextflowRunnerImages["25.04.3"]; got != "example.com/runner:25.04.3" {
		t.Fatalf("runner image mapping = %q", got)
	}
	if got := cfg.WDLRunnerImages["1.12.1"]; got != "example.com/wdl-runner:1.12.1" {
		t.Fatalf("wdl runner image mapping = %q", got)
	}
	if !cfg.WDLAllowExternalImports {
		t.Fatal("expected WDL external import flag to be enabled")
	}
	if !cfg.TaskRejectOnMaxViolation {
		t.Fatal("expected task max-resource policy to reject when configured")
	}
	if len(cfg.ImagePullSecrets) != 2 {
		t.Fatalf("image pull secrets = %v", cfg.ImagePullSecrets)
	}
	if cfg.ReconcilerInterval.String() != "11s" {
		t.Fatalf("reconciler interval = %s", cfg.ReconcilerInterval)
	}
}

func TestLoad_SetsSnakemakeTaskImageDefault(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_SNAKEMAKE_RUNNER_IMAGE", "example.com/conquest-snakemake:latest")
	t.Setenv("CONQUEST_SNAKEMAKE_DEFAULT_DISK_MB", "12288")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.SnakemakeTaskImage != cfg.SnakemakeRunnerImage {
		t.Fatalf("task image = %q, runner image = %q", cfg.SnakemakeTaskImage, cfg.SnakemakeRunnerImage)
	}
	if cfg.SnakemakeDefaultDiskMB != 12288 {
		t.Fatalf("snakemake default disk = %d", cfg.SnakemakeDefaultDiskMB)
	}
}

func TestLoad_RejectsInvalidRunnerImageMap(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_NEXTFLOW_RUNNER_IMAGES", `{invalid`)

	if _, err := Load(); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestLoad_RejectsInvalidWDLRunnerImageMap(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_WDL_RUNNER_IMAGES", `{invalid`)

	if _, err := Load(); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestLoad_RejectsMissingSnakemakeRunnerImage(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_SNAKEMAKE_TASK_IMAGE", "example.com/conquest-snakemake:task")

	if _, err := Load(); err == nil {
		t.Fatal("expected snakemake image validation error")
	}
}

func TestLoad_RejectsInvalidSnakemakeDefaultDisk(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_SNAKEMAKE_DEFAULT_DISK_MB", "0")

	if _, err := Load(); err == nil {
		t.Fatal("expected snakemake disk validation error")
	}
}

func TestLoad_AcceptsObjectFSWorkspaceMode(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_WORKSPACE_MODE", "objectfs")
	t.Setenv("CONQUEST_WORKSPACE_SIZE", "20Gi")
	t.Setenv("CONQUEST_STORAGE_SECRET_NAME", "storage-secrets")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.WorkspaceMode != "objectfs" {
		t.Fatalf("workspace mode = %q", cfg.WorkspaceMode)
	}
}

func TestLoad_ObjectFSUsesExistingS3Config(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "my-bucket")
	t.Setenv("CONQUEST_WORKSPACE_MODE", "objectfs")
	t.Setenv("CONQUEST_WORKSPACE_SIZE", "50Gi")
	t.Setenv("CONQUEST_STORAGE_SECRET_NAME", "my-secrets")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// ObjectFS reuses the existing S3 config.
	if cfg.S3Bucket != "my-bucket" {
		t.Fatalf("S3Bucket = %q", cfg.S3Bucket)
	}
	if cfg.WorkspaceSize != "50Gi" {
		t.Fatalf("WorkspaceSize = %q", cfg.WorkspaceSize)
	}
	if cfg.StorageSecretName != "my-secrets" {
		t.Fatalf("StorageSecretName = %q", cfg.StorageSecretName)
	}
}

func TestLoad_DefaultsToRestrictedPodSecurity(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.PodSecurity != "restricted" {
		t.Fatalf("pod security = %q, want restricted", cfg.PodSecurity)
	}
	if cfg.PodRunAsUser != 1000 || cfg.PodRunAsGroup != 1000 {
		t.Fatalf("pod UID:GID = %d:%d, want 1000:1000", cfg.PodRunAsUser, cfg.PodRunAsGroup)
	}
}

func TestLoad_RejectsRootUIDForRestrictedPodSecurity(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_POD_RUN_AS_USER", "0")

	if _, err := Load(); err == nil {
		t.Fatal("expected root UID to be rejected for restricted pod security")
	}
}

func TestLoad_RejectsInvalidPodSecurity(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_POD_SECURITY", "privileged")

	if _, err := Load(); err == nil {
		t.Fatal("expected invalid pod security profile error")
	}
}

func TestLoad_RejectsInvalidWorkspaceMode(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_WORKSPACE_MODE", "invalid")

	if _, err := Load(); err == nil {
		t.Fatal("expected invalid workspace mode error")
	}
}

func TestLoad_FloorsTaskMemoryByDefault(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_SNAKEMAKE_RUNNER_IMAGE", "example.com/conquest-snakemake:latest")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.TaskMinRAMGb != 0.125 {
		t.Fatalf("default task RAM floor = %v, want 0.125", cfg.TaskMinRAMGb)
	}

	t.Setenv("CONQUEST_TASK_MIN_RAM_GB", "0")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.TaskMinRAMGb != 0 {
		t.Fatalf("task RAM floor with CONQUEST_TASK_MIN_RAM_GB=0 = %v, want 0", cfg.TaskMinRAMGb)
	}
}

func TestLoad_ReadsTaskHelperResources(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.TaskHelperResources != "" {
		t.Fatalf("default task helper resources = %q, want none", cfg.TaskHelperResources)
	}

	raw := `{"limits": {"cpu": "500m"}}`
	t.Setenv("CONQUEST_TASK_HELPER_RESOURCES", raw)
	cfg, err = Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.TaskHelperResources != raw {
		t.Fatalf("task helper resources = %q, want %q", cfg.TaskHelperResources, raw)
	}
}

// clearAuthEnv unsets the auth settings for the test, so values exported
// in the environment don't leak in.
func clearAuthEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"CONQUEST_AUTH_ENABLED", "CONQUEST_AUTH_SERVICE_INFO_PUBLIC", "CONQUEST_AUTH_CONFIG", "CONQUEST_RUNNER_SECRET"} {
		t.Setenv(key, "")
	}
}

func TestLoad_AuthDefaults(t *testing.T) {
	clearAuthEnv(t)
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.AuthEnabled || !cfg.AuthServiceInfoPublic || cfg.AuthConfigFile != "/etc/conquest/auth/config.yaml" {
		t.Fatalf("auth = %v, service-info public %v, file %q", cfg.AuthEnabled, cfg.AuthServiceInfoPublic, cfg.AuthConfigFile)
	}
}

func TestLoad_AuthSettings(t *testing.T) {
	clearAuthEnv(t)
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_S3_BUCKET", "conquest")
	t.Setenv("CONQUEST_AUTH_ENABLED", "true")
	t.Setenv("CONQUEST_AUTH_SERVICE_INFO_PUBLIC", "false")
	t.Setenv("CONQUEST_AUTH_CONFIG", "/config/auth.yaml")
	t.Setenv("CONQUEST_RUNNER_SECRET", strings.Repeat("r", 32))

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.AuthEnabled || cfg.AuthServiceInfoPublic || cfg.AuthConfigFile != "/config/auth.yaml" {
		t.Fatalf("auth = %v, service-info public %v, file %q", cfg.AuthEnabled, cfg.AuthServiceInfoPublic, cfg.AuthConfigFile)
	}
}

func TestLoad_RejectsInvalidAuthSwitch(t *testing.T) {
	for _, key := range []string{"CONQUEST_AUTH_ENABLED", "CONQUEST_AUTH_SERVICE_INFO_PUBLIC"} {
		t.Run(key, func(t *testing.T) {
			clearAuthEnv(t)
			t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
			t.Setenv("CONQUEST_S3_BUCKET", "conquest")
			t.Setenv(key, "ture")
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("err = %v, want an error naming %s", err, key)
			}
		})
	}
}

func TestLoad_RunnerSecret(t *testing.T) {
	cases := []struct {
		name, auth, secret, wantErr string
	}{
		{"unset, auth off: open callbacks", "", "", ""},
		{"set, auth off", "", strings.Repeat("r", 32), ""},
		{"set, auth on", "true", strings.Repeat("r", 32), ""},
		{"too short", "", strings.Repeat("r", 31), "at least 32 bytes"},
		{"unset, auth on", "true", "", "needs CONQUEST_RUNNER_SECRET"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clearAuthEnv(t)
			t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
			t.Setenv("CONQUEST_S3_BUCKET", "conquest")
			t.Setenv("CONQUEST_AUTH_ENABLED", c.auth)
			t.Setenv("CONQUEST_RUNNER_SECRET", c.secret)
			cfg, err := Load()
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.RunnerSecret != c.secret {
				t.Fatalf("RunnerSecret = %q", cfg.RunnerSecret)
			}
		})
	}
}

func TestLoad_CORSAndServiceInfo(t *testing.T) {
	base := func(t *testing.T) {
		clearAuthEnv(t)
		t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
		t.Setenv("CONQUEST_S3_BUCKET", "conquest")
		for _, k := range []string{"CONQUEST_CORS_ALLOWED_ORIGINS", "CONQUEST_SERVICE_INFO_ID", "CONQUEST_SERVICE_INFO_NAME",
			"CONQUEST_SERVICE_INFO_ORGANIZATION_NAME", "CONQUEST_SERVICE_INFO_ORGANIZATION_URL", "CONQUEST_SERVICE_INFO_VERSION",
			"CONQUEST_SERVICE_INFO_DESCRIPTION", "CONQUEST_SERVICE_INFO_CONTACT_URL", "CONQUEST_SERVICE_INFO_DOCUMENTATION_URL",
			"CONQUEST_SERVICE_INFO_ENVIRONMENT"} {
			t.Setenv(k, "")
		}
	}

	t.Run("defaults", func(t *testing.T) {
		base(t)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.CORSAllowedOrigins) != 0 || !cfg.ServiceInfo.IsZero() {
			t.Fatalf("origins %v, service-info %+v", cfg.CORSAllowedOrigins, cfg.ServiceInfo)
		}
	})
	t.Run("origins", func(t *testing.T) {
		base(t)
		t.Setenv("CONQUEST_CORS_ALLOWED_ORIGINS", "https://portal.example.org, http://localhost:3000")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(cfg.CORSAllowedOrigins, " ") != "https://portal.example.org http://localhost:3000" {
			t.Fatalf("origins %v", cfg.CORSAllowedOrigins)
		}
	})
	t.Run("wildcard origin", func(t *testing.T) {
		base(t)
		t.Setenv("CONQUEST_CORS_ALLOWED_ORIGINS", "*")
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_CORS_ALLOWED_ORIGINS") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("complete service-info", func(t *testing.T) {
		base(t)
		t.Setenv("CONQUEST_SERVICE_INFO_ID", "org.example.conquest")
		t.Setenv("CONQUEST_SERVICE_INFO_NAME", "Conquest")
		t.Setenv("CONQUEST_SERVICE_INFO_ORGANIZATION_NAME", "Example")
		t.Setenv("CONQUEST_SERVICE_INFO_ORGANIZATION_URL", "https://example.org")
		t.Setenv("CONQUEST_SERVICE_INFO_VERSION", "1.0.0")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.ServiceInfo.ID != "org.example.conquest" || cfg.ServiceInfo.OrganizationURL != "https://example.org" {
			t.Fatalf("service-info %+v", cfg.ServiceInfo)
		}
	})
	t.Run("incomplete service-info", func(t *testing.T) {
		base(t)
		t.Setenv("CONQUEST_SERVICE_INFO_ID", "org.example.conquest")
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_SERVICE_INFO_NAME") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestLoad_RunFiles(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	for _, k := range []string{"CONQUEST_RUN_FILES", "CONQUEST_PUBLIC_URL", "CONQUEST_STORAGE_GATEWAY_URL"} {
		t.Setenv(k, "")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.RunFiles || cfg.PublicURL != "" {
		t.Fatalf("run files %v, public URL %q; want on, none", cfg.RunFiles, cfg.PublicURL)
	}

	// the storage gateway's public URL is this server's
	t.Setenv("CONQUEST_STORAGE_GATEWAY_URL", "https://conquest.example.org")
	if cfg, err = Load(); err != nil || cfg.PublicURL != "https://conquest.example.org" {
		t.Fatalf("public URL %q, err %v; want the gateway URL", cfg.PublicURL, err)
	}
	t.Setenv("CONQUEST_PUBLIC_URL", " https://wes.example.org/conquest ")
	t.Setenv("CONQUEST_RUN_FILES", "false")
	if cfg, err = Load(); err != nil || cfg.PublicURL != "https://wes.example.org/conquest" || cfg.RunFiles {
		t.Fatalf("public URL %q, run files %v, err %v", cfg.PublicURL, cfg.RunFiles, err)
	}
	t.Setenv("CONQUEST_RUN_FILES", "nope")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_RUN_FILES") {
		t.Fatalf("err %v, want one naming CONQUEST_RUN_FILES", err)
	}
}

func TestLoad_RunFilesExpiry(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_RUN_FILES_URL_EXPIRY", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RunFilesURLExpiry != 0 {
		t.Fatalf("default expiry %v, want 0 (the package default)", cfg.RunFilesURLExpiry)
	}
	t.Setenv("CONQUEST_RUN_FILES_URL_EXPIRY", "90s")
	if cfg, err = Load(); err != nil || cfg.RunFilesURLExpiry != 90*time.Second {
		t.Fatalf("expiry %v, err %v; want 90s", cfg.RunFilesURLExpiry, err)
	}
	for _, bad := range []string{"soon", "0", "-1m", "2h"} {
		t.Setenv("CONQUEST_RUN_FILES_URL_EXPIRY", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_RUN_FILES_URL_EXPIRY") {
			t.Errorf("%q: err %v, want one naming CONQUEST_RUN_FILES_URL_EXPIRY", bad, err)
		}
	}
}

func TestLoad_RunFilesInlineMaxBytes(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_RUN_FILES_INLINE_MAX_BYTES", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RunFilesInlineMaxBytes != 0 {
		t.Fatalf("default cap %d, want 0 (the package default)", cfg.RunFilesInlineMaxBytes)
	}
	for v, want := range map[string]int64{"1048576": 1 << 20, " 16777216 ": MaxRunFilesInlineMaxBytes} {
		t.Setenv("CONQUEST_RUN_FILES_INLINE_MAX_BYTES", v)
		if cfg, err = Load(); err != nil || cfg.RunFilesInlineMaxBytes != want {
			t.Errorf("%q: cap %d, err %v; want %d", v, cfg.RunFilesInlineMaxBytes, err, want)
		}
	}
	for _, bad := range []string{"2MiB", "0", "-1", "16777217", "1e6"} {
		t.Setenv("CONQUEST_RUN_FILES_INLINE_MAX_BYTES", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_RUN_FILES_INLINE_MAX_BYTES") {
			t.Errorf("%q: err %v, want one naming CONQUEST_RUN_FILES_INLINE_MAX_BYTES", bad, err)
		}
	}
}

func TestLoad_TaskProvenance(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_TASK_PROVENANCE", "")
	cfg, err := Load()
	if err != nil || !cfg.TaskProvenance {
		t.Fatalf("task provenance %v, err %v; want on by default", cfg != nil && cfg.TaskProvenance, err)
	}
	t.Setenv("CONQUEST_TASK_PROVENANCE", "false")
	if cfg, err = Load(); err != nil || cfg.TaskProvenance {
		t.Fatalf("task provenance %v, err %v; want off", cfg.TaskProvenance, err)
	}
	t.Setenv("CONQUEST_TASK_PROVENANCE", "nope")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_TASK_PROVENANCE") {
		t.Fatalf("err %v, want one naming CONQUEST_TASK_PROVENANCE", err)
	}
}

func TestLoad_TaskUsage(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_TASK_USAGE", "")
	cfg, err := Load()
	if err != nil || !cfg.TaskUsage {
		t.Fatalf("task usage %v, err %v; want on by default", cfg != nil && cfg.TaskUsage, err)
	}
	t.Setenv("CONQUEST_TASK_USAGE", "false")
	if cfg, err = Load(); err != nil || cfg.TaskUsage {
		t.Fatalf("task usage %v, err %v; want off", cfg.TaskUsage, err)
	}
	t.Setenv("CONQUEST_TASK_USAGE", "nope")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_TASK_USAGE") {
		t.Fatalf("err %v, want one naming CONQUEST_TASK_USAGE", err)
	}
}

func TestLoad_NextflowCO2Footprint(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_NEXTFLOW_CO2FOOTPRINT", "")
	cfg, err := Load()
	if err != nil || cfg.NextflowCO2Footprint {
		t.Fatalf("nf-co2footprint %v, err %v; want off by default", cfg != nil && cfg.NextflowCO2Footprint, err)
	}
	t.Setenv("CONQUEST_NEXTFLOW_CO2FOOTPRINT", "true")
	if cfg, err = Load(); err != nil || !cfg.NextflowCO2Footprint {
		t.Fatalf("nf-co2footprint %v, err %v; want on", cfg != nil && cfg.NextflowCO2Footprint, err)
	}
	t.Setenv("CONQUEST_NEXTFLOW_CO2FOOTPRINT", "nope")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_NEXTFLOW_CO2FOOTPRINT") {
		t.Fatalf("err %v, want one naming CONQUEST_NEXTFLOW_CO2FOOTPRINT", err)
	}
}

func TestLoad_NextflowCO2Presets(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_NEXTFLOW_CO2FOOTPRINT", "true")
	t.Setenv("CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS", "")
	cfg, err := Load()
	if err != nil || len(cfg.NextflowCO2Presets) != 0 {
		t.Fatalf("presets %v, err %v; want none by default", cfg, err)
	}
	t.Setenv("CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS", `{"tesk-fi":{"location":"FI","pue":1.4,"machineType":"compute cluster"}}`)
	if cfg, err = Load(); err != nil || cfg.NextflowCO2Presets["tesk-fi"].Location != "FI" {
		t.Fatalf("presets %v, err %v", cfg, err)
	}
	t.Setenv("CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS", `{"tesk-fi":{"location":"FI","pue":9,"machineType":"compute cluster"}}`)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS") {
		t.Fatalf("err %v, want one naming CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS", err)
	}
	// presets without the plugin allowed: refused, not ignored
	t.Setenv("CONQUEST_NEXTFLOW_CO2FOOTPRINT", "false")
	t.Setenv("CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS", `{"tesk-fi":{"location":"FI","pue":1.4,"machineType":"local"}}`)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_NEXTFLOW_CO2FOOTPRINT") {
		t.Fatalf("err %v, want a refusal of presets without the switch", err)
	}
}

func TestLoad_RunLogInterval(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_RUN_LOG_INTERVAL", "")
	cfg, err := Load()
	if err != nil || cfg.RunLogInterval != 30*time.Second {
		t.Fatalf("run log interval %v, err %v; want 30s by default", cfg, err)
	}
	for v, want := range map[string]time.Duration{"0": 0, "10s": 10 * time.Second, " 2m ": 2 * time.Minute} {
		t.Setenv("CONQUEST_RUN_LOG_INTERVAL", v)
		if cfg, err = Load(); err != nil || cfg.RunLogInterval != want {
			t.Errorf("%q: run log interval %v, err %v; want %s", v, cfg, err, want)
		}
	}
	for _, bad := range []string{"nope", "-1s", "10", "100ms"} {
		t.Setenv("CONQUEST_RUN_LOG_INTERVAL", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_RUN_LOG_INTERVAL") {
			t.Errorf("%q: err %v, want one naming CONQUEST_RUN_LOG_INTERVAL", bad, err)
		}
	}
}

func TestLoad_TaskLogs(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_TASK_LOGS", "")
	cfg, err := Load()
	if err != nil || !cfg.TaskLogs {
		t.Fatalf("task logs %v, err %v; want on by default", cfg != nil && cfg.TaskLogs, err)
	}
	t.Setenv("CONQUEST_TASK_LOGS", "false")
	if cfg, err = Load(); err != nil || cfg.TaskLogs {
		t.Fatalf("task logs %v, err %v; want off", cfg.TaskLogs, err)
	}
	t.Setenv("CONQUEST_TASK_LOGS", "nope")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_TASK_LOGS") {
		t.Fatalf("err %v, want one naming CONQUEST_TASK_LOGS", err)
	}
}
