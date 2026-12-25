package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/anuragxxd/conquest/internal/cors"
	nfengine "github.com/anuragxxd/conquest/internal/engine/nextflow"
	"github.com/anuragxxd/conquest/internal/runbucket"
	"github.com/anuragxxd/conquest/internal/runlog"
	"github.com/anuragxxd/conquest/internal/runnerauth"
	"github.com/anuragxxd/conquest/internal/storage"
	"github.com/anuragxxd/conquest/internal/storagegw"
)

// MaxRunFilesURLExpiry caps CONQUEST_RUN_FILES_URL_EXPIRY: a presigned
// URL can't be revoked, so it must stop working soon. It equals
// runfiles.MaxExpiry (tested in cmd/conquest).
const MaxRunFilesURLExpiry = time.Hour

// MaxRunFilesInlineMaxBytes caps CONQUEST_RUN_FILES_INLINE_MAX_BYTES (16
// MiB): the server holds each inline answer in memory. It equals
// runfiles.MaxInlineMaxBytes (tested in cmd/conquest).
const MaxRunFilesInlineMaxBytes int64 = 16 << 20

type Config struct {
	HTTPAddr                      string
	PostgresDSN                   string
	S3Bucket                      string
	S3Endpoint                    string
	S3Region                      string
	K8sNamespace                  string
	LayoutVersion                 string
	PageSizeMax                   int
	ServiceAccount                string
	ConquestImage                 string
	RunnerImage                   string
	InternalBaseURL               string
	NextflowRunnerImages          map[string]string
	WDLRunnerImage                string
	WDLRunnerImages               map[string]string
	SnakemakeRunnerImage          string
	SnakemakeTaskImage            string
	SnakemakeRunnerImages         map[string]string // version -> runner image overrides
	SnakemakeTaskImages           map[string]string // version -> task image overrides
	WDLAllowExternalImports       bool
	SnakemakeDefaultJobs          int
	SnakemakeDefaultDiskMB        int
	RunnerEphemeralStorageRequest string
	RunnerEphemeralStorageLimit   string
	StorageSecretName             string
	ImagePullSecrets              []string
	ReconcilerInterval            time.Duration
	// AsyncDispatch stores new TES tasks QUEUED and submits them from a
	// background dispatcher (default true); false submits them before the
	// create request is answered.
	AsyncDispatch       bool
	DispatchWorkers     int
	DispatchMaxAttempts int

	// Task-level resource policy (applies to both Nextflow and Snakemake).
	TaskDefaultCPUCores      int
	TaskDefaultRAMGb         float64
	TaskDefaultDiskGb        float64
	TaskMaxCPUCores          int
	TaskMaxRAMGb             float64
	TaskMaxDiskGb            float64
	TaskRejectOnMaxViolation bool
	TaskMinCPUCores          int
	TaskMinRAMGb             float64
	TaskMinDiskGb            float64

	// Workspace configuration — controls how runner and task pods share a
	// filesystem. Default is "emptydir" (current behavior). Set to "pvc" to
	// create a per-run PersistentVolumeClaim for shared workspace. Set to
	// "objectfs" to mount an S3-backed filesystem via the Yandex S3 CSI driver.
	WorkspaceMode         string // "emptydir", "pvc", or "objectfs"
	WorkspaceAccessMode   string // "RWX" or "RWO" (only used when mode is "pvc")
	WorkspaceStorageClass string // optional; empty uses cluster default
	WorkspaceSize         string // e.g. "10Gi" (used when mode is "pvc" or "objectfs")

	// ObjectFS CSI secret — the Yandex S3 CSI driver expects keys
	// accessKeyID, secretAccessKey, endpoint. This secret is referenced
	// by the static PVs that Conquest creates per run.
	ObjectFSCSISecretName      string // default: "csi-s3-secret"
	ObjectFSCSISecretNamespace string // default: same as K8sNamespace

	// Pod security for runner and task pods. "restricted" (default) satisfies
	// the restricted Pod Security Standard and runs every container as
	// PodRunAsUser/PodRunAsGroup. "baseline" lets executor images run as the
	// user they declare, which is often root.
	PodSecurity   string // "restricted" or "baseline"
	PodRunAsUser  int64  // default: 1000
	PodRunAsGroup int64  // default: 1000; also the pod fsGroup

	// TaskHelperResources are the resources of the helper containers of task
	// pods (copy-tools, stage-in) as JSON in the shape of a container's
	// `resources`. Empty (default): none. Parsed and validated at startup
	// (see k8s.ParseHelperResources).
	TaskHelperResources string

	// FederationConfigFile is the YAML file of remote TES endpoints and
	// routing rules (see internal/backend/routing). Empty: every task runs
	// on the local Kubernetes backend.
	FederationConfigFile string

	// AuthEnabled requires bearer access tokens on the public WES and TES
	// APIs (see internal/auth); false (default): the APIs are open.
	AuthEnabled bool
	// AuthServiceInfoPublic keeps the service-info endpoints open when
	// AuthEnabled (default true).
	AuthServiceInfoPublic bool
	// AuthConfigFile is the YAML file of trusted issuers, audiences and
	// service clients, read when AuthEnabled.
	AuthConfigFile string

	// StorageGatewayURL is the storage gateway's public base URL, as remote
	// TES endpoints reach this server. Empty: the gateway is off.
	StorageGatewayURL string
	// RunFiles serves each run's logs and outputs to its callers
	// (CONQUEST_RUN_FILES, default true; see internal/runfiles) and names
	// them by those URLs in WES responses instead of s3:// URIs. Needs
	// S3Endpoint.
	RunFiles bool
	// TaskProvenance stores each remote task's provenance record, read from
	// its endpoint when it ends, under its run's outputs
	// (CONQUEST_TASK_PROVENANCE, default true; see internal/provenance).
	TaskProvenance bool
	// TaskUsage does the same with each remote task's usage record
	// (CONQUEST_TASK_USAGE, default true).
	TaskUsage bool
	// NextflowCO2Footprint allows the optional Nextflow plugin
	// nf-co2footprint where the Nextflow runtime pins it and the runner
	// image carries that version (CONQUEST_NEXTFLOW_CO2FOOTPRINT, default
	// false; see internal/engine/nextflow, OptionalPlugins).
	NextflowCO2Footprint bool
	// NextflowCO2Presets are the operator's nf-co2footprint settings that
	// runs pick by name (CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS, a JSON
	// object; needs NextflowCO2Footprint). Empty: runs can't use the plugin.
	NextflowCO2Presets map[string]nfengine.CO2Preset
	// TaskLogs stores the executors' stdout and stderr of each task that
	// ends, where its backend reports them (remote TES endpoints), under
	// its run's logs (CONQUEST_TASK_LOGS, default true; see
	// internal/tasklogs).
	TaskLogs bool
	// PublicURL is this server's base URL as WES callers reach it
	// (CONQUEST_PUBLIC_URL), the prefix of run file URLs. Default:
	// StorageGatewayURL; empty: those URLs are paths on this server.
	PublicURL string
	// RunFilesURLExpiry bounds each presigned run file URL
	// (CONQUEST_RUN_FILES_URL_EXPIRY, at most MaxRunFilesURLExpiry); zero:
	// the run files default (5m).
	RunFilesURLExpiry time.Duration
	// RunLogInterval is how often runners upload the run log while the
	// workflow engine runs (CONQUEST_RUN_LOG_INTERVAL, default 30s; 0: only
	// once at the end), passed on to runner Jobs.
	RunLogInterval time.Duration
	// RunFilesInlineMaxBytes caps the run files' inline answers
	// (CONQUEST_RUN_FILES_INLINE_MAX_BYTES, at most
	// MaxRunFilesInlineMaxBytes; 413 above it); zero: the run files default
	// (2 MiB).
	RunFilesInlineMaxBytes int64
	// StorageGatewaySecret signs gateway URLs (at least 32 bytes).
	StorageGatewaySecret string
	// StorageGatewayKeyID names StorageGatewaySecret in the capabilities it
	// signs (CONQUEST_STORAGE_GATEWAY_KEY_ID); empty: derived from it.
	StorageGatewayKeyID string
	// StorageGatewayPreviousSecret is the secret StorageGatewaySecret
	// replaced (CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET): capabilities it
	// signed keep working until StorageGatewayPreviousUntil. Empty: none.
	StorageGatewayPreviousSecret string
	// StorageGatewayPreviousKeyID names StorageGatewayPreviousSecret
	// (CONQUEST_STORAGE_GATEWAY_PREVIOUS_KEY_ID); empty: derived from it.
	StorageGatewayPreviousKeyID string
	// StorageGatewayPreviousUntil ends the overlap of the two secrets
	// (CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL, RFC 3339); required
	// with StorageGatewayPreviousSecret.
	StorageGatewayPreviousUntil time.Time
	// StorageGatewayLegacyURLs also accepts gateway URLs of the earlier
	// format, with a task-wide capability in the path, for tasks created
	// before the upgrade (CONQUEST_STORAGE_GATEWAY_LEGACY_URLS, default
	// true for now; a later release turns it off by default).
	StorageGatewayLegacyURLs bool
	// StorageGatewayPresignExpiry bounds each presigned URL the gateway's
	// redirects hand out (CONQUEST_STORAGE_GATEWAY_PRESIGN_EXPIRY, from
	// storagegw.MinPresignExpiry to storagegw.MaxPresignExpiry); zero: the
	// gateway's default (15m).
	StorageGatewayPresignExpiry time.Duration
	// StorageGatewayGrace is how long after a task ends, unless it was
	// canceled, its gateway URLs keep working
	// (CONQUEST_STORAGE_GATEWAY_GRACE); zero: the gateway's default (10m).
	StorageGatewayGrace time.Duration
	// StorageGatewayMaxLifetime is how long after a task was created its
	// gateway URLs work at most, whatever its state
	// (CONQUEST_STORAGE_GATEWAY_MAX_LIFETIME); zero: the gateway's default
	// (168h).
	StorageGatewayMaxLifetime time.Duration
	// S3PublicEndpoint is the S3 endpoint as remote endpoints reach it, used
	// in the gateway's presigned URLs. Default: S3Endpoint.
	S3PublicEndpoint string
	// StorageIsolation gives local task pods no S3 credentials: they reach
	// their objects through the storage gateway, and every task is bounded
	// to its run's root (see internal/isolation). Needs
	// StorageGatewaySecret.
	StorageIsolation bool
	// RunBuckets selects where each run's objects live and which S3
	// credentials its runner gets (see internal/runbucket). Default
	// "shared": every run in S3Bucket, runners with StorageSecretName.
	RunBuckets runbucket.Mode
	// RunBucketsOBC configures RunBuckets "obc" (CONQUEST_RUN_BUCKETS_OBC_*,
	// see runbucket.ParseOBCConfig); its Namespace is K8sNamespace. Zero
	// for other modes.
	RunBucketsOBC runbucket.OBCConfig
	// RunRetention is how long a terminal run's data (its objects, or its
	// own bucket) stays before it is deleted (CONQUEST_RUN_RETENTION, see
	// internal/retention). 0: forever (the default). Needs S3Endpoint.
	RunRetention time.Duration

	// RunnerSecret derives each run's runner token (see
	// internal/runnerauth; at least 32 bytes). Set: the runner callback API
	// accepts only the token of the run in its path. Empty: that API is
	// open, which AuthEnabled refuses.
	RunnerSecret string

	// CORSAllowedOrigins are the exact origins of browser front ends that
	// may call the public WES and TES APIs (see internal/cors). Empty
	// (default): no CORS headers.
	CORSAllowedOrigins []string

	// ServiceInfo holds the GA4GH service-info base fields WES
	// service-info answers with; all empty (default): none.
	ServiceInfo ServiceInfo
}

// ServiceInfo holds the GA4GH service-info base fields
// (CONQUEST_SERVICE_INFO_*).
type ServiceInfo struct {
	ID               string
	Name             string
	Description      string
	OrganizationName string
	OrganizationURL  string
	ContactURL       string
	DocumentationURL string
	Environment      string
	Version          string
}

// IsZero reports whether no field is set.
func (s ServiceInfo) IsZero() bool { return s == ServiceInfo{} }

// defaultTaskMinRAMGb floors task memory at 128 MiB. Workflows compute memory
// from input sizes (nf-core/sarek gives BWAMEM1_INDEX 244 KB for its test
// genome), and the task's memory becomes its container's limit: below a few
// MiB the container can't even start (exit 128). Set
// CONQUEST_TASK_MIN_RAM_GB=0 to disable.
const defaultTaskMinRAMGb = 0.125

func Load() (*Config, error) {
	// A mistyped auth switch must not silently leave the APIs open, so
	// these two fail on values that aren't booleans (unlike envBoolOr).
	authEnabled, err := envBoolStrict("CONQUEST_AUTH_ENABLED", false)
	if err != nil {
		return nil, err
	}
	authServiceInfoPublic, err := envBoolStrict("CONQUEST_AUTH_SERVICE_INFO_PUBLIC", true)
	if err != nil {
		return nil, err
	}
	// strict too: turning it off may be meant to stop serving files
	runFiles, err := envBoolStrict("CONQUEST_RUN_FILES", true)
	if err != nil {
		return nil, err
	}
	// strict: turning it off is meant to refuse the old URLs
	gatewayLegacyURLs, err := envBoolStrict("CONQUEST_STORAGE_GATEWAY_LEGACY_URLS", true)
	if err != nil {
		return nil, err
	}
	taskProvenance, err := envBoolStrict("CONQUEST_TASK_PROVENANCE", true)
	if err != nil {
		return nil, err
	}
	taskUsage, err := envBoolStrict("CONQUEST_TASK_USAGE", true)
	if err != nil {
		return nil, err
	}
	taskLogs, err := envBoolStrict("CONQUEST_TASK_LOGS", true)
	if err != nil {
		return nil, err
	}
	nextflowCO2Footprint, err := envBoolStrict("CONQUEST_NEXTFLOW_CO2FOOTPRINT", false)
	if err != nil {
		return nil, err
	}
	nextflowCO2Presets, err := nfengine.ParseCO2Presets(os.Getenv("CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS"))
	if err != nil {
		return nil, fmt.Errorf("parse CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS: %w", err)
	}
	if len(nextflowCO2Presets) > 0 && !nextflowCO2Footprint {
		return nil, fmt.Errorf("CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS needs CONQUEST_NEXTFLOW_CO2FOOTPRINT=true")
	}

	nextflowRunnerImages := map[string]string{}
	if raw := strings.TrimSpace(os.Getenv("CONQUEST_NEXTFLOW_RUNNER_IMAGES")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &nextflowRunnerImages); err != nil {
			return nil, fmt.Errorf("parse CONQUEST_NEXTFLOW_RUNNER_IMAGES: %w", err)
		}
	}

	wdlRunnerImages := map[string]string{}
	if raw := strings.TrimSpace(os.Getenv("CONQUEST_WDL_RUNNER_IMAGES")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &wdlRunnerImages); err != nil {
			return nil, fmt.Errorf("parse CONQUEST_WDL_RUNNER_IMAGES: %w", err)
		}
	}

	snakemakeRunnerImages := map[string]string{}
	if raw := strings.TrimSpace(os.Getenv("CONQUEST_SNAKEMAKE_RUNNER_IMAGES")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &snakemakeRunnerImages); err != nil {
			return nil, fmt.Errorf("parse CONQUEST_SNAKEMAKE_RUNNER_IMAGES: %w", err)
		}
	}
	snakemakeTaskImages := map[string]string{}
	if raw := strings.TrimSpace(os.Getenv("CONQUEST_SNAKEMAKE_TASK_IMAGES")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &snakemakeTaskImages); err != nil {
			return nil, fmt.Errorf("parse CONQUEST_SNAKEMAKE_TASK_IMAGES: %w", err)
		}
	}

	c := &Config{
		HTTPAddr:                      envOr("CONQUEST_HTTP_ADDR", ":8080"),
		PostgresDSN:                   envOr("CONQUEST_POSTGRES_DSN", "postgres://conquest:conquest@localhost:5432/conquest?sslmode=disable"),
		S3Bucket:                      envOr("CONQUEST_S3_BUCKET", "conquest-workflows"),
		S3Endpoint:                    envOr("CONQUEST_S3_ENDPOINT", ""),
		S3Region:                      envOr("CONQUEST_S3_REGION", "us-east-1"),
		FederationConfigFile:          strings.TrimSpace(os.Getenv("CONQUEST_FEDERATION_CONFIG")),
		AuthEnabled:                   authEnabled,
		AuthServiceInfoPublic:         authServiceInfoPublic,
		AuthConfigFile:                envOr("CONQUEST_AUTH_CONFIG", "/etc/conquest/auth/config.yaml"),
		StorageGatewayURL:             strings.TrimSpace(os.Getenv("CONQUEST_STORAGE_GATEWAY_URL")),
		RunFiles:                      runFiles,
		TaskProvenance:                taskProvenance,
		TaskUsage:                     taskUsage,
		TaskLogs:                      taskLogs,
		NextflowCO2Footprint:          nextflowCO2Footprint,
		NextflowCO2Presets:            nextflowCO2Presets,
		PublicURL:                     strings.TrimSpace(os.Getenv("CONQUEST_PUBLIC_URL")),
		StorageGatewaySecret:          os.Getenv("CONQUEST_STORAGE_GATEWAY_SECRET"),
		StorageGatewayKeyID:           strings.TrimSpace(os.Getenv("CONQUEST_STORAGE_GATEWAY_KEY_ID")),
		StorageGatewayPreviousSecret:  os.Getenv("CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET"),
		StorageGatewayPreviousKeyID:   strings.TrimSpace(os.Getenv("CONQUEST_STORAGE_GATEWAY_PREVIOUS_KEY_ID")),
		StorageGatewayLegacyURLs:      gatewayLegacyURLs,
		RunnerSecret:                  os.Getenv("CONQUEST_RUNNER_SECRET"),
		S3PublicEndpoint:              strings.TrimSpace(os.Getenv("CONQUEST_S3_PUBLIC_ENDPOINT")),
		StorageIsolation:              envBoolOr("CONQUEST_STORAGE_ISOLATION", false),
		K8sNamespace:                  envOr("CONQUEST_K8S_NAMESPACE", "conquest"),
		LayoutVersion:                 envOr("CONQUEST_LAYOUT_VERSION", storage.LayoutVersion),
		PageSizeMax:                   envIntOr("CONQUEST_PAGE_SIZE_MAX", 256),
		ServiceAccount:                envOr("CONQUEST_SERVICE_ACCOUNT", "conquest"),
		ConquestImage:                 envOr("CONQUEST_IMAGE", "docker.io/anurag1201/conquest:latest"),
		RunnerImage:                   envOr("CONQUEST_RUNNER_IMAGE", "docker.io/anurag1201/conquest-nf-24.10.4-runner:latest"),
		InternalBaseURL:               envOr("CONQUEST_INTERNAL_BASE_URL", "http://conquest.services.svc"),
		NextflowRunnerImages:          nextflowRunnerImages,
		WDLRunnerImage:                envOr("CONQUEST_WDL_RUNNER_IMAGE", "docker.io/anurag1201/conquest-wdl-runner:latest"),
		WDLRunnerImages:               wdlRunnerImages,
		SnakemakeRunnerImage:          strings.TrimSpace(os.Getenv("CONQUEST_SNAKEMAKE_RUNNER_IMAGE")),
		SnakemakeTaskImage:            strings.TrimSpace(os.Getenv("CONQUEST_SNAKEMAKE_TASK_IMAGE")),
		SnakemakeRunnerImages:         snakemakeRunnerImages,
		SnakemakeTaskImages:           snakemakeTaskImages,
		WDLAllowExternalImports:       envBoolOr("CONQUEST_WDL_ALLOW_EXTERNAL_IMPORTS", false),
		SnakemakeDefaultJobs:          envIntOr("CONQUEST_SNAKEMAKE_DEFAULT_JOBS", 32),
		SnakemakeDefaultDiskMB:        envIntOr("CONQUEST_SNAKEMAKE_DEFAULT_DISK_MB", 8192),
		RunnerEphemeralStorageRequest: envOr("CONQUEST_RUNNER_EPHEMERAL_STORAGE_REQUEST", "20Gi"),
		RunnerEphemeralStorageLimit:   envOr("CONQUEST_RUNNER_EPHEMERAL_STORAGE_LIMIT", "40Gi"),
		StorageSecretName:             envOr("CONQUEST_STORAGE_SECRET_NAME", "storage-secrets"),
		ImagePullSecrets:              envCSV("CONQUEST_IMAGE_PULL_SECRETS"),
		ReconcilerInterval:            envDurationOr("CONQUEST_RECONCILER_INTERVAL", 5*time.Second),
		AsyncDispatch:                 envBoolOr("CONQUEST_ASYNC_DISPATCH", true),
		DispatchWorkers:               envIntOr("CONQUEST_DISPATCH_WORKERS", 8),
		DispatchMaxAttempts:           envIntOr("CONQUEST_DISPATCH_MAX_ATTEMPTS", 20),

		TaskDefaultCPUCores:      envIntOr("CONQUEST_TASK_DEFAULT_CPU_CORES", 1),
		TaskDefaultRAMGb:         envFloat64Or("CONQUEST_TASK_DEFAULT_RAM_GB", 2),
		TaskDefaultDiskGb:        envFloat64Or("CONQUEST_TASK_DEFAULT_DISK_GB", 8),
		TaskMaxCPUCores:          envIntOr("CONQUEST_TASK_MAX_CPU_CORES", 0),
		TaskMaxRAMGb:             envFloat64Or("CONQUEST_TASK_MAX_RAM_GB", 0),
		TaskMaxDiskGb:            envFloat64Or("CONQUEST_TASK_MAX_DISK_GB", 0),
		TaskRejectOnMaxViolation: envBoolOr("CONQUEST_TASK_REJECT_ON_MAX_VIOLATION", false),
		TaskMinCPUCores:          envIntOr("CONQUEST_TASK_MIN_CPU_CORES", 0),
		TaskMinRAMGb:             envFloat64Or("CONQUEST_TASK_MIN_RAM_GB", defaultTaskMinRAMGb),
		TaskMinDiskGb:            envFloat64Or("CONQUEST_TASK_MIN_DISK_GB", 0),

		WorkspaceMode:         envOr("CONQUEST_WORKSPACE_MODE", "emptydir"),
		WorkspaceAccessMode:   envOr("CONQUEST_WORKSPACE_ACCESS_MODE", "RWX"),
		WorkspaceStorageClass: strings.TrimSpace(os.Getenv("CONQUEST_WORKSPACE_STORAGE_CLASS")),
		WorkspaceSize:         envOr("CONQUEST_WORKSPACE_SIZE", "10Gi"),

		ObjectFSCSISecretName:      envOr("CONQUEST_OBJECTFS_CSI_SECRET_NAME", "csi-s3-secret"),
		ObjectFSCSISecretNamespace: strings.TrimSpace(os.Getenv("CONQUEST_OBJECTFS_CSI_SECRET_NAMESPACE")), // defaults to K8sNamespace below

		PodSecurity:   envOr("CONQUEST_POD_SECURITY", "restricted"),
		PodRunAsUser:  int64(envIntOr("CONQUEST_POD_RUN_AS_USER", 1000)),
		PodRunAsGroup: int64(envIntOr("CONQUEST_POD_RUN_AS_GROUP", 1000)),

		TaskHelperResources: strings.TrimSpace(os.Getenv("CONQUEST_TASK_HELPER_RESOURCES")),
	}

	// Default CSI secret namespace to the K8s namespace if not explicitly set.
	if c.ObjectFSCSISecretNamespace == "" {
		c.ObjectFSCSISecretNamespace = c.K8sNamespace
	}

	if c.PostgresDSN == "" {
		return nil, fmt.Errorf("CONQUEST_POSTGRES_DSN is required")
	}
	if c.S3Bucket == "" {
		return nil, fmt.Errorf("CONQUEST_S3_BUCKET is required")
	}
	if c.LayoutVersion == "" {
		return nil, fmt.Errorf("CONQUEST_LAYOUT_VERSION is required")
	}
	if c.SnakemakeRunnerImage == "" && c.SnakemakeTaskImage != "" {
		return nil, fmt.Errorf("CONQUEST_SNAKEMAKE_RUNNER_IMAGE is required when CONQUEST_SNAKEMAKE_TASK_IMAGE is set")
	}
	if c.SnakemakeRunnerImage != "" && c.SnakemakeTaskImage == "" {
		c.SnakemakeTaskImage = c.SnakemakeRunnerImage
	}
	if c.SnakemakeDefaultJobs <= 0 {
		return nil, fmt.Errorf("CONQUEST_SNAKEMAKE_DEFAULT_JOBS must be greater than zero")
	}
	if c.SnakemakeDefaultDiskMB <= 0 {
		return nil, fmt.Errorf("CONQUEST_SNAKEMAKE_DEFAULT_DISK_MB must be greater than zero")
	}
	if c.RunnerEphemeralStorageRequest == "" {
		return nil, fmt.Errorf("CONQUEST_RUNNER_EPHEMERAL_STORAGE_REQUEST is required")
	}
	if c.RunnerEphemeralStorageLimit == "" {
		return nil, fmt.Errorf("CONQUEST_RUNNER_EPHEMERAL_STORAGE_LIMIT is required")
	}

	if v := strings.TrimSpace(os.Getenv("CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL")); v != "" {
		if c.StorageGatewayPreviousUntil, err = time.Parse(time.RFC3339, v); err != nil {
			return nil, fmt.Errorf("CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL must be an RFC 3339 time, got %q", v)
		}
		if c.StorageGatewayPreviousSecret == "" {
			return nil, fmt.Errorf("CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL needs CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET")
		}
	}
	for _, d := range []struct {
		key      string
		min, max time.Duration // 0: none
		dst      *time.Duration
	}{
		{"CONQUEST_STORAGE_GATEWAY_PRESIGN_EXPIRY", storagegw.MinPresignExpiry, storagegw.MaxPresignExpiry, &c.StorageGatewayPresignExpiry},
		{"CONQUEST_STORAGE_GATEWAY_GRACE", 0, 0, &c.StorageGatewayGrace},
		{"CONQUEST_STORAGE_GATEWAY_MAX_LIFETIME", 0, 0, &c.StorageGatewayMaxLifetime},
	} {
		v := strings.TrimSpace(os.Getenv(d.key))
		if v == "" {
			continue
		}
		parsed, err := time.ParseDuration(v)
		if err != nil || parsed <= 0 || parsed < d.min || (d.max > 0 && parsed > d.max) {
			limit := "above 0"
			if d.max > 0 {
				limit = fmt.Sprintf("from %s to %s", d.min, d.max)
			}
			return nil, fmt.Errorf("%s must be a duration %s, such as 30m, got %q", d.key, limit, v)
		}
		*d.dst = parsed
	}
	if c.StorageGatewayPreviousKeyID != "" && c.StorageGatewayPreviousSecret == "" {
		return nil, fmt.Errorf("CONQUEST_STORAGE_GATEWAY_PREVIOUS_KEY_ID needs CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET")
	}
	if c.StorageGatewayPreviousSecret != "" {
		if len(c.StorageGatewayPreviousSecret) < 32 {
			return nil, fmt.Errorf("CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET must be at least 32 bytes")
		}
		if c.StorageGatewayPreviousUntil.IsZero() {
			return nil, fmt.Errorf("CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET needs CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL")
		}
	}

	if v := strings.TrimSpace(os.Getenv("CONQUEST_STORAGE_ISOLATION")); v != "" {
		if _, err := strconv.ParseBool(v); err != nil {
			return nil, fmt.Errorf("CONQUEST_STORAGE_ISOLATION must be true or false, got %q", v)
		}
	}
	if c.StorageIsolation {
		if len(c.StorageGatewaySecret) < 32 {
			return nil, fmt.Errorf("CONQUEST_STORAGE_ISOLATION needs CONQUEST_STORAGE_GATEWAY_SECRET (at least 32 bytes)")
		}
		if c.S3Endpoint == "" {
			return nil, fmt.Errorf("CONQUEST_STORAGE_ISOLATION needs CONQUEST_S3_ENDPOINT")
		}
	}

	if c.RunBuckets, err = runbucket.ParseMode(os.Getenv(runbucket.EnvMode)); err != nil {
		return nil, err
	}
	if err := runbucket.CheckDeployment(c.RunBuckets, c.StorageIsolation, c.WorkspaceMode); err != nil {
		return nil, err
	}
	if c.RunBuckets == runbucket.ModeOBC {
		if c.RunBucketsOBC, err = runbucket.ParseOBCConfig(os.Getenv); err != nil {
			return nil, err
		}
		// The server sets Instance from the database (pg.InstanceID).
		c.RunBucketsOBC.Namespace = c.K8sNamespace
	}

	if v := strings.TrimSpace(os.Getenv("CONQUEST_RUN_RETENTION")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return nil, fmt.Errorf("CONQUEST_RUN_RETENTION must be a duration such as 720h (0: off), got %q", v)
		}
		c.RunRetention = d
	}
	if c.RunRetention > 0 && c.S3Endpoint == "" {
		return nil, fmt.Errorf("CONQUEST_RUN_RETENTION needs CONQUEST_S3_ENDPOINT to delete runs' objects")
	}

	if v := strings.TrimSpace(os.Getenv("CONQUEST_RUN_FILES_URL_EXPIRY")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 || d > MaxRunFilesURLExpiry {
			return nil, fmt.Errorf("CONQUEST_RUN_FILES_URL_EXPIRY must be a duration above 0 and at most %s, such as 5m, got %q", MaxRunFilesURLExpiry, v)
		}
		c.RunFilesURLExpiry = d
	}
	if v := strings.TrimSpace(os.Getenv("CONQUEST_RUN_FILES_INLINE_MAX_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 || n > MaxRunFilesInlineMaxBytes {
			return nil, fmt.Errorf("CONQUEST_RUN_FILES_INLINE_MAX_BYTES must be a number of bytes above 0 and at most %d, such as 2097152, got %q", MaxRunFilesInlineMaxBytes, v)
		}
		c.RunFilesInlineMaxBytes = n
	}

	if c.RunLogInterval, err = runlog.ParseInterval(os.Getenv(runlog.EnvInterval)); err != nil {
		return nil, err
	}

	if c.RunnerSecret != "" && len(c.RunnerSecret) < runnerauth.MinSecretBytes {
		return nil, fmt.Errorf("CONQUEST_RUNNER_SECRET must be at least %d bytes", runnerauth.MinSecretBytes)
	}
	if c.AuthEnabled && c.RunnerSecret == "" {
		return nil, fmt.Errorf("CONQUEST_AUTH_ENABLED needs CONQUEST_RUNNER_SECRET: without it, the runner callback API reaches every run unauthenticated")
	}

	c.ServiceInfo = ServiceInfo{
		ID:               strings.TrimSpace(os.Getenv("CONQUEST_SERVICE_INFO_ID")),
		Name:             strings.TrimSpace(os.Getenv("CONQUEST_SERVICE_INFO_NAME")),
		Description:      strings.TrimSpace(os.Getenv("CONQUEST_SERVICE_INFO_DESCRIPTION")),
		OrganizationName: strings.TrimSpace(os.Getenv("CONQUEST_SERVICE_INFO_ORGANIZATION_NAME")),
		OrganizationURL:  strings.TrimSpace(os.Getenv("CONQUEST_SERVICE_INFO_ORGANIZATION_URL")),
		ContactURL:       strings.TrimSpace(os.Getenv("CONQUEST_SERVICE_INFO_CONTACT_URL")),
		DocumentationURL: strings.TrimSpace(os.Getenv("CONQUEST_SERVICE_INFO_DOCUMENTATION_URL")),
		Environment:      strings.TrimSpace(os.Getenv("CONQUEST_SERVICE_INFO_ENVIRONMENT")),
		Version:          strings.TrimSpace(os.Getenv("CONQUEST_SERVICE_INFO_VERSION")),
	}
	origins, err := cors.ParseOrigins(os.Getenv("CONQUEST_CORS_ALLOWED_ORIGINS"))
	if err != nil {
		return nil, fmt.Errorf("CONQUEST_CORS_ALLOWED_ORIGINS: %w", err)
	}
	c.CORSAllowedOrigins = origins
	if c.PublicURL == "" {
		c.PublicURL = c.StorageGatewayURL
	}

	if si := c.ServiceInfo; !si.IsZero() {
		// GA4GH service-info requires these (the chart's deployment.yaml
		// checks the same list).
		required := []struct{ name, value string }{
			{"CONQUEST_SERVICE_INFO_ID", si.ID},
			{"CONQUEST_SERVICE_INFO_NAME", si.Name},
			{"CONQUEST_SERVICE_INFO_ORGANIZATION_NAME", si.OrganizationName},
			{"CONQUEST_SERVICE_INFO_ORGANIZATION_URL", si.OrganizationURL},
			{"CONQUEST_SERVICE_INFO_VERSION", si.Version},
		}
		for _, f := range required {
			if f.value == "" {
				return nil, fmt.Errorf("%s is required when any CONQUEST_SERVICE_INFO_* is set", f.name)
			}
		}
	}

	// Pod security validation.
	switch c.PodSecurity {
	case "restricted":
		if c.PodRunAsUser <= 0 {
			return nil, fmt.Errorf("CONQUEST_POD_RUN_AS_USER must be a non-root UID when CONQUEST_POD_SECURITY is 'restricted', got %d", c.PodRunAsUser)
		}
		if c.PodRunAsGroup < 0 {
			return nil, fmt.Errorf("CONQUEST_POD_RUN_AS_GROUP must not be negative, got %d", c.PodRunAsGroup)
		}
	case "baseline":
		// valid
	default:
		return nil, fmt.Errorf("CONQUEST_POD_SECURITY must be 'restricted' or 'baseline', got %q", c.PodSecurity)
	}

	// Workspace validation.
	switch c.WorkspaceMode {
	case "emptydir", "pvc", "objectfs":
		// valid
	default:
		return nil, fmt.Errorf("CONQUEST_WORKSPACE_MODE must be 'emptydir', 'pvc', or 'objectfs', got %q", c.WorkspaceMode)
	}
	if c.WorkspaceMode == "pvc" {
		switch c.WorkspaceAccessMode {
		case "RWX", "RWO":
			// valid
		default:
			return nil, fmt.Errorf("CONQUEST_WORKSPACE_ACCESS_MODE must be 'RWX' or 'RWO', got %q", c.WorkspaceAccessMode)
		}
		if c.WorkspaceSize == "" {
			return nil, fmt.Errorf("CONQUEST_WORKSPACE_SIZE is required when workspace mode is 'pvc'")
		}
	}
	if c.WorkspaceMode == "objectfs" {
		if c.S3Bucket == "" {
			return nil, fmt.Errorf("CONQUEST_S3_BUCKET is required when workspace mode is 'objectfs'")
		}
		if c.WorkspaceSize == "" {
			return nil, fmt.Errorf("CONQUEST_WORKSPACE_SIZE is required when workspace mode is 'objectfs'")
		}
		if c.StorageSecretName == "" {
			return nil, fmt.Errorf("CONQUEST_STORAGE_SECRET_NAME is required when workspace mode is 'objectfs'")
		}
	}

	return c, nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envFloat64Or(key string, fallback float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return fallback
	}
	return f
}

func envDurationOr(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}

func envCSV(key string) []string {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		out = append(out, part)
	}
	return out
}

func envBoolOr(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

// envBoolStrict is envBoolOr for settings where a typo must not fall back
// to the default: a value that isn't a boolean is an error.
func envBoolStrict(key string, fallback bool) (bool, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false, got %q", key, v)
	}
	return b, nil
}
