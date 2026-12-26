package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	// The filer runs inside the user's executor image, which may ship no CA
	// bundle at all (quay.io/nextflow/bash doesn't). Embedded roots are used
	// only when the system has none, so S3 over TLS works from any image.
	_ "golang.org/x/crypto/x509roots/fallback"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/anuragxxd/conquest/internal/adapter"
	"github.com/anuragxxd/conquest/internal/api"
	"github.com/anuragxxd/conquest/internal/api/tes"
	"github.com/anuragxxd/conquest/internal/api/wes"
	"github.com/anuragxxd/conquest/internal/backend"
	k8sbackend "github.com/anuragxxd/conquest/internal/backend/k8s"
	"github.com/anuragxxd/conquest/internal/backend/remote"
	"github.com/anuragxxd/conquest/internal/backend/routing"
	"github.com/anuragxxd/conquest/internal/config"
	"github.com/anuragxxd/conquest/internal/controller"
	"github.com/anuragxxd/conquest/internal/cors"
	"github.com/anuragxxd/conquest/internal/dispatcher"
	"github.com/anuragxxd/conquest/internal/filer"
	"github.com/anuragxxd/conquest/internal/isolation"
	"github.com/anuragxxd/conquest/internal/objstore"
	"github.com/anuragxxd/conquest/internal/provenance"
	"github.com/anuragxxd/conquest/internal/reconciler"
	"github.com/anuragxxd/conquest/internal/repository/pg"
	"github.com/anuragxxd/conquest/internal/runbucket"
	"github.com/anuragxxd/conquest/internal/runfiles"
	"github.com/anuragxxd/conquest/internal/runnerauth"
	"github.com/anuragxxd/conquest/internal/storage"
	"github.com/anuragxxd/conquest/internal/storagegw"
	"github.com/anuragxxd/conquest/internal/tasklogs"
	"github.com/anuragxxd/conquest/internal/taskpolicy"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	// Subcommand dispatch.
	if len(os.Args) >= 3 && os.Args[1] == "filer" && os.Args[2] == "stage-in" {
		if err := runFilerStageIn(log); err != nil {
			log.Error("stage-in failed", "err", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	if len(os.Args) >= 3 && os.Args[1] == "filer" && os.Args[2] == "exec" {
		filer.RunExecWrapper(log)
		// RunExecWrapper calls syscall.Exit, so we never reach here.
		os.Exit(0)
	}

	if len(os.Args) >= 3 && os.Args[1] == "runner" && os.Args[2] == "nextflow" {
		if err := runRunnerNextflow(log); err != nil {
			log.Error("runner nextflow failed", "err", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	if len(os.Args) >= 3 && os.Args[1] == "runner" && os.Args[2] == "snakemake" {
		if err := runRunnerSnakemake(log); err != nil {
			log.Error("runner snakemake failed", "err", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	if len(os.Args) >= 3 && os.Args[1] == "runner" && os.Args[2] == "wdl" {
		if err := runRunnerWDL(log); err != nil {
			log.Error("runner wdl failed", "err", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	// Load config.
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	log.Info("starting conquest",
		"addr", cfg.HTTPAddr,
		"bucket", cfg.S3Bucket,
		"namespace", cfg.K8sNamespace,
	)

	// Connect to Postgres.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, cfg.PostgresDSN)
	if err != nil {
		return fmt.Errorf("connect postgres: %w", err)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping postgres: %w", err)
	}
	log.Info("connected to postgres")

	// Repositories.
	runStore := pg.NewRunStore(pool)
	taskStore := pg.NewTaskStore(pool)
	eventStore := pg.NewEventStore(pool)

	// Storage layout.
	layout := storage.Layout{Bucket: cfg.S3Bucket, Version: cfg.LayoutVersion}

	adapters := []adapter.RunAdapter{
		adapter.NewNextflowRunAdapter(adapter.NextflowRunAdapterConfig{
			DefaultRunnerImage:    cfg.RunnerImage,
			RunnerImagesByVersion: cfg.NextflowRunnerImages,
			InternalBaseURL:       cfg.InternalBaseURL,
			S3Endpoint:            cfg.S3Endpoint,
			S3Region:              cfg.S3Region,
			CO2Footprint:          cfg.NextflowCO2Footprint,
			CO2Presets:            cfg.NextflowCO2Presets,
		}),
	}
	if cfg.WDLRunnerImage != "" || len(cfg.WDLRunnerImages) > 0 {
		adapters = append(adapters, adapter.NewWDLRunAdapter(adapter.WDLRunAdapterConfig{
			DefaultRunnerImage:    cfg.WDLRunnerImage,
			RunnerImagesByVersion: cfg.WDLRunnerImages,
			InternalBaseURL:       cfg.InternalBaseURL,
			S3Endpoint:            cfg.S3Endpoint,
			S3Region:              cfg.S3Region,
			WorkspaceMode:         cfg.WorkspaceMode,
			AllowExternalImports:  cfg.WDLAllowExternalImports,
		}))
	}
	if cfg.SnakemakeRunnerImage != "" || len(cfg.SnakemakeRunnerImages) > 0 {
		adapters = append(adapters, adapter.NewSnakemakeRunAdapter(adapter.SnakemakeRunAdapterConfig{
			DefaultRunnerImage:    cfg.SnakemakeRunnerImage,
			DefaultTaskImage:      cfg.SnakemakeTaskImage,
			RunnerImagesByVersion: cfg.SnakemakeRunnerImages,
			TaskImagesByVersion:   cfg.SnakemakeTaskImages,
			DefaultJobs:           cfg.SnakemakeDefaultJobs,
			DefaultDiskMB:         cfg.SnakemakeDefaultDiskMB,
			InternalBaseURL:       cfg.InternalBaseURL,
			S3Endpoint:            cfg.S3Endpoint,
			S3Region:              cfg.S3Region,
		}))
	}
	adapterRegistry := adapter.NewRegistry(adapters...)

	// Controller.
	runCtrl := controller.NewRunController(runStore, taskStore, eventStore, layout, adapterRegistry, log)
	serverCreds := serverCredentials()
	// The Kubernetes API: runner and task Jobs, and obc run buckets. Only
	// inside a cluster.
	k8sCfg, k8sErr := rest.InClusterConfig()
	if cfg.RunBuckets == runbucket.ModeOBC {
		// claims carry this Conquest's identity: the orphan sweep of run
		// retention lists only its own
		if cfg.RunBucketsOBC.Instance, err = pg.InstanceID(ctx, pool); err != nil {
			return err
		}
	}
	runBuckets, err := newRunBuckets(cfg, serverCreds, inClusterClients(k8sCfg, k8sErr))
	if err != nil {
		return err
	}
	// Runner and task pods must not run as the server's own ServiceAccount.
	if k8sCfg != nil {
		if err := enforcePodServiceAccount(cfg, k8sCfg.BearerTokenFile, log); err != nil {
			return err
		}
	}
	runCtrl.SetRunBuckets(runBuckets)
	log.Info("run buckets", "mode", cfg.RunBuckets)
	// The server reads each run's objects in the run's bucket, with the
	// run's credentials.
	runAccess, err := newRunAccess(cfg, serverCreds, runStore, runBuckets)
	switch {
	// without access, runs in their own buckets couldn't be served
	case cfg.RunBuckets.PerRun() && err != nil:
		return fmt.Errorf("%s=%s: %w", runbucket.EnvMode, cfg.RunBuckets, err)
	case cfg.RunBuckets.PerRun() && runAccess == nil:
		return fmt.Errorf("%s=%s needs CONQUEST_S3_ENDPOINT", runbucket.EnvMode, cfg.RunBuckets)
	case err != nil:
		log.Warn("workflow outputs artifact loading disabled", "err", err)
	case runAccess != nil:
		runCtrl.SetRunObjects(runAccess)
	}
	runRetention, err := newRunRetention(cfg, serverCreds, runBuckets, runStore, pg.NewLeases(pool), log)
	if err != nil {
		return err
	}
	if runRetention != nil {
		log.Info("run retention on: run data is deleted once runs ended longer ago than the retention period", "retention", cfg.RunRetention)
	}

	// Workspace config is shared between task and run backends.
	wsCfg := k8sbackend.WorkspaceConfig{
		Mode:                       cfg.WorkspaceMode,
		AccessMode:                 cfg.WorkspaceAccessMode,
		StorageClass:               cfg.WorkspaceStorageClass,
		Size:                       cfg.WorkspaceSize,
		S3Bucket:                   cfg.S3Bucket,
		S3Endpoint:                 cfg.S3Endpoint,
		LayoutVersion:              cfg.LayoutVersion,
		StorageSecretName:          cfg.StorageSecretName,
		ObjectFSCSISecretName:      cfg.ObjectFSCSISecretName,
		ObjectFSCSISecretNamespace: cfg.ObjectFSCSISecretNamespace,
	}

	// Pod security is shared between task and run backends.
	podSecurity := k8sbackend.PodSecurityConfig{
		Restricted: cfg.PodSecurity == "restricted",
		RunAsUser:  cfg.PodRunAsUser,
		RunAsGroup: cfg.PodRunAsGroup,
	}

	// Resources of the task pods' helper containers; none unless configured.
	helperResources, err := k8sbackend.ParseHelperResources(cfg.TaskHelperResources)
	if err != nil {
		return fmt.Errorf("CONQUEST_TASK_HELPER_RESOURCES: %w", err)
	}

	// Storage gateway: created here with storage isolation, which local task
	// pods need; otherwise below, only for remote endpoints.
	var gateway *storagegw.Gateway
	var gatewayStore remote.Storage
	if cfg.StorageIsolation {
		gateway, gatewayStore, err = newStorageGateway(cfg, layout, taskStore, runStore, runAccess, log)
		if err != nil {
			return err
		}
	}

	// Try to create K8s backend (only works inside a K8s cluster).
	var taskBackend *k8sbackend.Backend
	var clientset kubernetes.Interface
	if k8sErr != nil {
		log.Warn("not running in k8s cluster, TES backend disabled", "err", k8sErr)
	} else {
		clientset, err = kubernetes.NewForConfig(k8sCfg)
		if err != nil {
			return fmt.Errorf("create k8s client: %w", err)
		}

		backendCfg := k8sbackend.Config{
			Namespace:         cfg.K8sNamespace,
			ConquestImage:     cfg.ConquestImage,
			S3Endpoint:        cfg.S3Endpoint,
			S3Bucket:          cfg.S3Bucket,
			S3Region:          cfg.S3Region,
			ServiceAccount:    cfg.ServiceAccount,
			StorageSecretName: cfg.StorageSecretName,
			ImagePullSecrets:  cfg.ImagePullSecrets,
			Workspace:         wsCfg,
			PodSecurity:       podSecurity,
			HelperResources:   helperResources,
		}
		if cfg.StorageIsolation {
			backendCfg.TaskStorageURL = func(taskID string) string {
				return gateway.TaskRoot(cfg.InternalBaseURL, taskID)
			}
		}
		taskBackend = k8sbackend.NewBackend(clientset, backendCfg, log)
		log.Info("k8s backend enabled",
			"namespace", cfg.K8sNamespace,
			"conquest_image", cfg.ConquestImage,
			"pod_security", cfg.PodSecurity,
		)
	}

	// Runner tokens for the runner callback API.
	var runnerTokens *runnerauth.Tokens
	if cfg.RunnerSecret != "" {
		runnerTokens, err = runnerauth.New([]byte(cfg.RunnerSecret))
		if err != nil {
			return fmt.Errorf("CONQUEST_RUNNER_SECRET: %w", err)
		}
		log.Info("runner callback API needs per-run runner tokens")
	} else {
		log.Warn("CONQUEST_RUNNER_SECRET is not set: the runner callback API (/internal/runs/...) is open and reaches every run; keep it off public routes")
	}

	// Run-level backend (Nextflow runner Jobs).
	var runBackend *k8sbackend.RunBackend
	if clientset != nil {
		runBackendCfg := k8sbackend.RunConfig{
			Namespace:               cfg.K8sNamespace,
			ServiceAccount:          cfg.ServiceAccount,
			StorageSecretName:       cfg.StorageSecretName,
			ImagePullSecrets:        cfg.ImagePullSecrets,
			EphemeralStorageRequest: cfg.RunnerEphemeralStorageRequest,
			EphemeralStorageLimit:   cfg.RunnerEphemeralStorageLimit,
			Workspace:               wsCfg,
			PodSecurity:             podSecurity,
			RunLogInterval:          cfg.RunLogInterval.String(),
		}
		if runnerTokens != nil {
			runBackendCfg.RunnerToken = runnerTokens.Token
		}
		runBackend = k8sbackend.NewRunBackend(clientset, runBackendCfg, log)
		log.Info("run backend enabled",
			"namespace", cfg.K8sNamespace,
			"internal_base_url", cfg.InternalBaseURL,
		)
	}

	// Task backend: the local Kubernetes backend, wrapped in the routing
	// backend when remote TES endpoints are configured.
	var tasks backend.TaskBackend
	var routed *routing.Backend // tasks when they are routed to remote endpoints
	gatewayID := ""
	if taskBackend != nil {
		tasks = taskBackend
		if cfg.FederationConfigFile != "" {
			fedCfg, err := routing.LoadConfig(cfg.FederationConfigFile)
			if err != nil {
				return err
			}
			if err := checkFederationRunBuckets(cfg.RunBuckets, fedCfg); err != nil {
				return err
			}
			if gateway == nil {
				gateway, gatewayStore, err = newStorageGateway(cfg, layout, taskStore, runStore, runAccess, log)
				if err != nil {
					return err
				}
			}
			fedStorage := gatewayStore
			if cfg.StorageGatewayURL == "" {
				fedStorage = nil // isolation only: no URLs remote endpoints can reach
			}
			routed, err = routing.New(fedCfg, taskBackend, runStore, cfg.S3Bucket, fedStorage, log)
			if err != nil {
				return err
			}
			// capabilities per submission attempt (internal/storagegw)
			routed.SetAttempts(taskStore)
			tasks = routed
			gatewayID = fedCfg.GatewayID
			names := make([]string, len(fedCfg.Endpoints))
			for i, ep := range fedCfg.Endpoints {
				names[i] = ep.Name
			}
			log.Info("task routing enabled",
				"endpoints", names,
				"rules", len(fedCfg.Routing.Rules),
				"client_hints", fedCfg.Routing.ClientHints,
				"gateway_id", gatewayID,
			)
		}
	} else if cfg.FederationConfigFile != "" {
		log.Warn("federation config ignored: no local task backend")
	}

	// Wire backends into the controller.
	if runBackend != nil {
		runCtrl.SetRunBackend(runBackend)
	}
	if tasks != nil {
		runCtrl.SetTaskBackend(tasks)
	}

	// HTTP handlers.
	wesHandler := wes.NewHandler(runCtrl)
	wesHandler.SetSubmitTimeout(submitTimeout)
	wesHandler.SetServiceInfo(wes.ServiceInfoBase{
		ID:               cfg.ServiceInfo.ID,
		Name:             cfg.ServiceInfo.Name,
		Description:      cfg.ServiceInfo.Description,
		Organization:     &wes.Organization{Name: cfg.ServiceInfo.OrganizationName, URL: cfg.ServiceInfo.OrganizationURL},
		ContactURL:       cfg.ServiceInfo.ContactURL,
		DocumentationURL: cfg.ServiceInfo.DocumentationURL,
		Environment:      cfg.ServiceInfo.Environment,
		Version:          cfg.ServiceInfo.Version,
	})
	// Run files: each run's logs and outputs, served to its callers.
	var fileObjects runfiles.Objects
	if runAccess != nil {
		fileObjects = runAccess
	}
	files, err := newRunFiles(cfg, runCtrl, fileObjects, log)
	if err != nil {
		return err
	}
	if files != nil {
		wesHandler.SetFiles(files)
		runCtrl.SetServableOutputs(runfiles.Servable)
	}
	// Task provenance: remote tasks' records attached to their runs.
	var provObjects provenance.Objects
	if runAccess != nil {
		provObjects = runAccess
	}
	taskProvenance := newTaskProvenance(cfg, routed, runCtrl, provObjects, files != nil, log)
	if taskProvenance != nil {
		wesHandler.SetTaskInfo(taskProvenance)
	}
	// task logs name the records' digests only with this
	var _ wes.RecordDigests = taskProvenance
	// Task logs: executors' stdout and stderr stored with their runs.
	var logObjects tasklogs.Objects
	if runAccess != nil {
		logObjects = runAccess
	}
	taskLogs := newTaskLogs(cfg, runCtrl, logObjects, files != nil, log)
	wesHandler.SetExecutorLogs(taskLogs)
	tesHandler := tes.NewHandler(runStore, taskStore, eventStore, tasks)
	if runnerTokens != nil {
		tesHandler.SetRunnerAuth(runnerTokens.Middleware(tes.RunLookup(runStore)))
	}
	if gatewayID != "" {
		tesHandler.SetGatewayID(gatewayID)
	}
	tesHandler.SetPolicy(&taskpolicy.Policy{
		Resources: taskpolicy.ResourceLimits{
			DefaultCPUCores: int32(cfg.TaskDefaultCPUCores),
			DefaultRAMGb:    cfg.TaskDefaultRAMGb,
			DefaultDiskGb:   cfg.TaskDefaultDiskGb,
			MaxCPUCores:     int32(cfg.TaskMaxCPUCores),
			MaxRAMGb:        cfg.TaskMaxRAMGb,
			MaxDiskGb:       cfg.TaskMaxDiskGb,
			MinCPUCores:     int32(cfg.TaskMinCPUCores),
			MinRAMGb:        cfg.TaskMinRAMGb,
			MinDiskGb:       cfg.TaskMinDiskGb,
		},
		RejectOnMaxViolation: cfg.TaskRejectOnMaxViolation,
	})

	// Router.
	var extraRoutes []func(chi.Router)
	if gateway != nil {
		extraRoutes = append(extraRoutes, gateway.Routes)
	}
	authCtx, authCancel := context.WithCancel(context.Background())
	defer authCancel()
	authn, err := newAuthMiddleware(authCtx, cfg, log)
	if err != nil {
		return err
	}
	// CORS wraps the router, so that preflight requests are answered before
	// routing and authentication.
	router := cors.Middleware(cfg.CORSAllowedOrigins, api.PublicPathPrefixes)(
		api.NewRouterWithAuth(wesHandler, tesHandler, authn, extraRoutes...))
	if len(cfg.CORSAllowedOrigins) > 0 {
		log.Info("CORS enabled on the public WES and TES APIs", "origins", cfg.CORSAllowedOrigins)
	}

	// Start reconcilers if backends are available.
	appCtx, appCancel := context.WithCancel(context.Background())
	defer appCancel()

	recCfg := reconciler.DefaultConfig()
	recCfg.PollInterval = cfg.ReconcilerInterval

	if tasks != nil {
		rec := reconciler.New(taskStore, eventStore, tasks, recCfg, log)
		// task logs first: both are independent, and the output is what
		// owners look at first
		observers := reconciler.TaskObservers{taskLogs}
		if taskProvenance != nil {
			observers = append(observers, taskProvenance)
		}
		rec.SetTaskObserver(observers)
		go rec.Run(appCtx)

		tesHandler.SetSubmitTimeout(taskSubmitTimeout)
		if cfg.AsyncDispatch {
			dispCfg := dispatcher.DefaultConfig()
			dispCfg.SubmitTimeout = taskSubmitTimeout
			dispCfg.Workers = cfg.DispatchWorkers
			dispCfg.MaxAttempts = cfg.DispatchMaxAttempts
			disp := dispatcher.New(taskStore, taskStore, eventStore, tasks, dispCfg, log)
			tesHandler.SetDispatcher(disp)
			go disp.Run(appCtx)
		}
	}

	if runBackend != nil {
		runRec := reconciler.NewRunReconciler(runStore, eventStore, runBackend, recCfg, log)
		runRec.SetWorkspaceCleaner(runBackend.WorkspaceStrategy())
		go runRec.Run(appCtx)
	}

	// Run retention: deletes the data of runs that ended longer ago than
	// CONQUEST_RUN_RETENTION, after their remaining Jobs and workspaces.
	if runRetention != nil {
		if runBackend != nil {
			runRetention.SetJobs(runBackend)
			runRetention.SetWorkspace(runBackend.WorkspaceStrategy())
		}
		go runRetention.Run(appCtx)
	}

	// HTTP server with graceful shutdown.
	srv := &http.Server{
		Addr:         cfg.HTTPAddr,
		Handler:      router,
		ReadTimeout:  serverReadTimeout,
		WriteTimeout: serverWriteTimeout,
		IdleTimeout:  serverIdleTimeout,
	}

	// Start server in a goroutine.
	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	// Wait for interrupt or error.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		log.Info("received signal, shutting down", "signal", sig)
	case err := <-errCh:
		return fmt.Errorf("server error: %w", err)
	}

	// Stop reconciler.
	appCancel()

	// Graceful shutdown.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}

	log.Info("server stopped")
	return nil
}

// gatewayStorage gives remote backends gateway URLs and S3 listings.
type gatewayStorage struct {
	*storagegw.Gateway
	lister *objstore.S3Client
	// with run buckets: each task's run's bucket and credentials
	tasks storagegw.TaskLookup
	runs  storagegw.RunStorage
	// with storage isolation: the gateway's bound, also for listings
	bound storagegw.Bound
}

// EntryURL issues a gateway capability URL for one remote task entry.
func (g gatewayStorage) EntryURL(taskID, bucket, key string, grant remote.Grant) string {
	return g.Gateway.EntryURL(taskID, bucket, key, storagegw.Grant{Write: grant.Write, Scope: gatewayScope(grant.Scope), Key: grant.Key, Attempt: grant.Attempt})
}

// gatewayScopes maps each remote scope to the gateway's.
var gatewayScopes = map[remote.Scope]storagegw.Scope{
	remote.ScopeObject:     storagegw.Object,
	remote.ScopePrefix:     storagegw.Prefix,
	remote.ScopeNamePrefix: storagegw.NamePrefix,
	remote.ScopeTree:       storagegw.Tree,
}

// gatewayScope maps a remote scope; one without a mapping is a programming
// error and must not widen silently.
func gatewayScope(s remote.Scope) storagegw.Scope {
	scope, ok := gatewayScopes[s]
	if !ok {
		panic(fmt.Sprintf("no storage gateway scope for remote scope %d", s))
	}
	return scope
}

func (g gatewayStorage) ListPrefix(ctx context.Context, bucket, prefix string) ([]string, error) {
	return g.lister.ListPrefix(ctx, bucket, prefix)
}

// ListTaskPrefix lists in the bucket of the task's run, with its credentials,
// and, with storage isolation, only below the task's bound, as the gateway
// does.
func (g gatewayStorage) ListTaskPrefix(ctx context.Context, taskID, bucket, prefix string) ([]string, error) {
	if g.runs == nil {
		return g.ListPrefix(ctx, bucket, prefix)
	}
	task, err := g.tasks.Get(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("task %s: %w", taskID, err)
	}
	if g.bound != nil {
		b, err := g.bound(ctx, task)
		if err != nil {
			return nil, err
		}
		if b == "" || !strings.HasPrefix(bucket+"/"+prefix, b) {
			return nil, fmt.Errorf("%s/%s is outside the bound of task %s", bucket, prefix, taskID)
		}
	}
	runBucket, store, err := g.runs(ctx, task)
	if err != nil {
		return nil, err
	}
	if bucket != runBucket {
		return nil, fmt.Errorf("bucket %q is not the bucket of task %s's run", bucket, taskID)
	}
	return store.ListPrefix(ctx, bucket, prefix)
}

// newStorageGateway creates the storage gateway if CONQUEST_STORAGE_GATEWAY_URL
// is set or storage isolation is on; otherwise it returns nils. With access,
// each task gets only its run's bucket, with the run's credentials.
func newStorageGateway(cfg *config.Config, layout storage.Layout, tasks storagegw.TaskLookup, runStates storagegw.RunStates, access *runbucket.Access, log *slog.Logger) (*storagegw.Gateway, remote.Storage, error) {
	if cfg.StorageGatewayURL == "" && !cfg.StorageIsolation {
		return nil, nil, nil
	}
	publicURL := cfg.StorageGatewayURL
	if publicURL == "" {
		// only local task pods use it, on their own address (TaskRoot)
		publicURL = cfg.InternalBaseURL
	}
	accessKey := strings.TrimSpace(os.Getenv("AWS_ACCESS_KEY_ID"))
	secretKey := strings.TrimSpace(os.Getenv("AWS_SECRET_ACCESS_KEY"))
	if accessKey == "" || secretKey == "" || cfg.S3Endpoint == "" {
		return nil, nil, fmt.Errorf("storage gateway needs CONQUEST_S3_ENDPOINT, AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY")
	}
	s3Client := func(endpoint string) (*objstore.S3Client, error) {
		return objstore.NewS3Client(objstore.S3Config{
			Endpoint:  strings.TrimPrefix(strings.TrimPrefix(endpoint, "https://"), "http://"),
			AccessKey: accessKey,
			SecretKey: secretKey,
			Region:    cfg.S3Region,
			UseSSL:    strings.HasPrefix(endpoint, "https://"),
		})
	}
	public := cfg.S3PublicEndpoint
	if public == "" {
		public = cfg.S3Endpoint
	}
	presigner, err := s3Client(public)
	if err != nil {
		return nil, nil, fmt.Errorf("storage gateway presign client: %w", err)
	}
	lister, err := s3Client(cfg.S3Endpoint)
	if err != nil {
		return nil, nil, fmt.Errorf("storage gateway S3 client: %w", err)
	}
	gw, err := storagegw.New(storagegw.Config{
		PublicURL:      publicURL,
		Secret:         []byte(cfg.StorageGatewaySecret),
		KeyID:          cfg.StorageGatewayKeyID,
		PreviousSecret: []byte(cfg.StorageGatewayPreviousSecret),
		PreviousKeyID:  cfg.StorageGatewayPreviousKeyID,
		PreviousUntil:  cfg.StorageGatewayPreviousUntil,
		LegacyURLs:     cfg.StorageGatewayLegacyURLs,
		Buckets:        []string{cfg.S3Bucket},
		PresignExpiry:  cfg.StorageGatewayPresignExpiry,
		Grace:          cfg.StorageGatewayGrace,
		MaxLifetime:    cfg.StorageGatewayMaxLifetime,
		SubmitWindow:   taskSubmitWindow,
	}, tasks, runStates, presigner, log)
	if err != nil {
		return nil, nil, err
	}
	st := gatewayStorage{Gateway: gw, lister: lister}
	if access != nil {
		st.tasks = tasks
		st.runs = gatewayRunStorage(access, cfg.S3Bucket, gatewayRunStore{Presigner: presigner, Lister: lister})
		gw.SetRunStorage(st.runs)
	}
	if cfg.StorageIsolation {
		if access != nil {
			st.bound = isolation.RunBoundIn(layout, access.Bucket)
			gw.SetBound(st.bound)
		} else {
			gw.SetBound(isolation.RunBound(layout))
		}
		gw.SetLister(lister)
		log.Info("storage isolation enabled: task pods get no S3 credentials", "gateway_url", cfg.InternalBaseURL, "s3_presign_endpoint", public)
	}
	log.Info("storage gateway enabled", "public_url", cfg.StorageGatewayURL, "s3_public_endpoint", public)
	return gw, st, nil
}
