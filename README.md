# Conquest

[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](https://www.apache.org/licenses/LICENSE-2.0)

Workflow execution service. Runs Nextflow, WDL, and Snakemake
pipelines on Kubernetes through GA4GH-standard APIs.

Conquest implements a [WES](https://ga4gh.github.io/workflow-execution-service-schemas/) (Workflow Execution Service) control plane
with an internal [TES](https://ga4gh.github.io/task-execution-schemas/) (Task Execution Service) backend. A single Go binary
handles all roles — API server, workflow runner, and task file staging —
depending on how it's invoked.

## Architecture

```
                           +----------+
                           |  Client  |
                           +----+-----+
                                |
                           WES API v1.1
                                |
  +-----------+     +-----------v----------+     +----------+
  |  Adapter  |<----|    Run Controller    |---->| Postgres |
  |  Registry |     |                      |<----|  (state) |
  |  NF / SMK |     +-----------+----------+     +----^-----+
  +-----------+                 |                      |
                                | K8s Job              | poll
                      +---------v----------+     +-----+------+
                      |    Runner Pod      |     | Reconciler |
                      | (NF / WDL / SMK)   |     | (K8s > DB) |
                      +---------+----------+     +------------+
                                |
                         TES v1.1 (internal)
                                |
                      +---------v----------+
                      |   Task K8s Jobs    |
                      |                    |
                      |  init: stage-in    |
                      |  main: executor    |
                      |  post: stage-out   |
                      +---------+----------+
                                |
                      +---------v----------+
                      |     S3 / MinIO     |
                      |   (object store)   |
                      +--------------------+
```

**How a workflow runs:**

1. Client submits a workflow via the **WES API**.
2. The **Run Controller** picks the right engine adapter, persists the run in
   Postgres, and creates a **Runner Job** on Kubernetes.
3. The runner executes the workflow engine (Nextflow, WDL, or Snakemake), which
   submits individual tasks back to Conquest's **internal TES API**.
4. Each task becomes a **K8s Job** — an init container stages inputs from S3,
   the executor runs the user command, then outputs are uploaded back to S3.
5. **Reconcilers** poll Kubernetes in the background and sync Job/Pod state
   back to Postgres.

Postgres is the system of record. S3 is the data plane. Kubernetes is the
compute layer.

## Supported Engines

| Engine    | Version  | Default | Execution Mode                                       |
|-----------|----------|---------|------------------------------------------------------|
| Nextflow  | 24.10.4  | Yes     | TES dispatch via [`nf-ga4gh`][nf-ga4gh] plugin       |
| Nextflow  | 25.04.3  |         | TES dispatch via [`nf-ga4gh`][nf-ga4gh] plugin       |
| Nextflow  | 25.10.2  |         | TES dispatch via [`nf-ga4gh`][nf-ga4gh] plugin       |
| Nextflow  | 25.10.4  |         | TES dispatch via [`nf-ga4gh`][nf-ga4gh] plugin       |
| WDL       | 1.12.1   | Yes     | [`miniwdl`][miniwdl] runner with TES-dispatch container backend |
| Snakemake | 9.17.3   | Yes     | TES dispatch via `conquest-tes` executor plugin      |
| Snakemake | 7.32.4   |         | Local execution in runner pod                        |

[nf-ga4gh]: https://github.com/nextflow-io/nf-ga4gh
[miniwdl]: https://miniwdl.readthedocs.io/

Nextflow versions use the upstream [`nf-ga4gh`][nf-ga4gh] plugin to submit
tasks to Conquest's TES API.

A Nextflow run's `workflow_engine_parameters` take a `revision` (a full
commit SHA, required) and optionally `entry`, `profiles`, `main_script` and
`co2footprint` (a preset's name; see below). `main_script` is the path of
the workflow's main script in the repository, for example
`workflows/qc/main.nf` for a repository with one workflow per folder: a
relative path of letters, digits, `.`, `_` and `-` segments, without `.` or
`..` segments, ending in `.nf` (a leading `./` is dropped; anything else is
refused with `400`). Nextflow then reads `nextflow.config` from the main
script's folder. Conquest passes the script as part of the project name
(`nextflow run <org>/<repo>/<path> -hub github`) rather than with
`-main-script`: Nextflow before 26.04 checks that the repository's default
main script exists before it clones it and ignores `-main-script` for that
check
([nextflow-io/nextflow#4465](https://github.com/nextflow-io/nextflow/issues/4465)).

The runner allows these Nextflow plugins (`NXF_PLUGINS_ALLOWED`): the
platform's own `nf-ga4gh` and `nf-amazon`, which every run loads, and
`nf-schema`, `nf-validation` (its predecessor, which older
nf-core-style workflows still declare), `nf-core-utils`, `nf-fgbio` and
`nf-prov`, which a workflow may declare. Nextflow refuses a run whose
configuration declares any other plugin.

The platform plugins are pinned per Nextflow version (`nf-ga4gh@1.4.0`
and `nf-amazon@2.9.0` for 25.10.x). A runner image can pin other versions
with the environment variable `CONQUEST_NEXTFLOW_PLUGIN_PINS`:
whitespace-separated `<id>@<version>` entries, each replacing the version
of one platform plugin (for example `nf-ga4gh@1.6.1-eoc.3`). The runner
reads it from its own image, and Conquest never sets it, so it applies only
where a deployment picks such an image for a Nextflow version
(`conquest.nextflowRunnerImages`); the image must carry those plugin
builds. A pin of another plugin, without a version, or of the same plugin
twice fails the run. The runner logs the plugins it asks for
(`nextflow platform plugins`). One such image, Nextflow 25.10.4 with an
unreleased nf-ga4gh build (temporary): `docker/nf-ga4gh-eoc/`, published
as `ghcr.io/<owner>/conquest-nf-25.10.4-nf-ga4gh-eoc-runner`. Its plugins
are in `NXF_PLUGINS_DIR`, outside `/.nextflow`, where runner pods mount an
empty volume.

`s3://` paths in a Nextflow run resolve against the WES's own object
store: the runner configures one S3 client for all buckets
(`aws.client.endpoint` with path-style access, `internal/adapter/nextflow.go`,
and the runner pod's storage credentials: the run's own bucket credentials
with `storageIsolation.runBuckets: obc`, otherwise the shared storage
Secret, which reaches every bucket and key it grants), and Nextflow (25.10) has no
endpoint or credentials per bucket. A parameter, profile or config value
that names a bucket of another S3 service, such as public reference data
on AWS (`s3://ngi-igenomes/...`), therefore fails (for example with
`NoSuchBucket` when nf-schema checks the file). Give such public data as
`https://` URLs instead (for example
`https://ngi-igenomes.s3.amazonaws.com/igenomes/...`), in the run's
parameters; a parameter file overrides a profile's value.

WDL uses a custom [`miniwdl`][miniwdl] container backend plugin (`python/miniwdl_conquest_tes`)
which dispatches every WDL task to Conquest's internal TES API. The WDL engine
name is `wdl`, and the current supported WDL language versions are `1.0` and
`1.1`.

The `conquest-tes` executor plugin (under `python/` in this repo) is a custom
Snakemake executor based on the upstream
[`snakemake-executor-plugin-tes`](https://github.com/snakemake/snakemake-executor-plugin-tes),
adapted for Conquest's internal TES API and S3 staging conventions.

The Snakemake runner starts Snakemake with `PYTHONHASHSEED=0`, whatever the
runner pod's environment says. Snakemake builds some job commands from Python
sets (for example the values of `--rerun-triggers`), whose order otherwise
changes with every process. With a fixed seed, a repeated job of a Snakemake
version that dispatches jobs through TES (8 and later) gives the same command
in its TES request in every run, which a job cache can recognise.

Snakemake 7.x predates the executor plugin system
([introduced in 8.0](https://snakemake.readthedocs.io/en/stable/getting_started/migration.html)),
so the `conquest-tes` plugin cannot be used. The entire workflow runs locally
inside the runner pod rather than being broken into individual TES tasks.

Each engine version gets its own Docker image with pinned dependencies. The
version is selected at submission time via `workflow_engine_version` in the WES
request — if omitted, the default is used.

### nf-co2footprint presets

Optional plugins can be allowed on top of the platform plugins, each pinned
to one version per Nextflow version: today only `nf-co2footprint@1.2.1`
(estimates of the tasks' energy use and emissions) for Nextflow 25.10.4,
and only for runs that pick one of the operator's presets. Every figure the
plugin writes is an estimate.

A deployment turns it on with `nextflow.co2footprint.enabled: true` in the
chart (`CONQUEST_NEXTFLOW_CO2FOOTPRINT`, off by default) and defines
presets in `nextflow.co2footprint.presets`
(`CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS`, a JSON object). Each preset
names the site's Electricity Maps zone (`location`, for example `FI` or
`US-CAL-CISO`), its PUE (`pue`, 1.0 to 3.0) and the plugin's machine type
(`machineType`: `local`, `compute cluster` or `cloud`). Preset names are
lowercase letters, digits and dashes, starting with a letter or digit,
at most 63 characters.

The server refuses to start on an invalid preset, an unknown field (for
example `emApiKey`), or presets while the switch is off.

A run picks a preset with `"co2footprint": "<name>"` in its
`workflow_engine_parameters`. It gets `400` for an unknown name, a
deployment without presets, a Nextflow version without the plugin, or an
engine other than Nextflow. Conquest then asks the runner for the plugin
(`CONQUEST_NEXTFLOW_OPTIONAL_PLUGINS`) and hands it the preset
(`CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESET`). The runner adds the plugin to
`NXF_PLUGINS_ALLOWED` only where its image carries the pinned version in
`NXF_PLUGINS_DIR` outside `/.nextflow` (`<dir>/nf-co2footprint-1.2.1`, with
that `Plugin-Version` in its manifest). Otherwise the run fails, with the
reason in its log, rather than run without the footprint it asked for. The
runner also removes nf-co2footprint from its image's own
`NXF_PLUGINS_ALLOWED`, if listed there: the plugin comes only as Conquest
asks for it.

Conquest's own config then declares `id 'nf-co2footprint@1.2.1'` next to
the platform plugins. Nextflow merges it after the workflow's config, and
its plugins replace the workflow's, so the run gets the pinned version
whatever version the workflow declares, or none. The config also sets the
preset's `location`, `pue` and `machineType`, and turns on the plugin's
trace, summary, report and data files, written to
`/workspace/co2footprint/` in the runner pod. Other plugin settings stay as
the workflow's config sets them. When Nextflow exits, also after a
failed run, the runner uploads these files to the run's
`outputs/co2footprint/` (see Run files).

Runs without a preset never get the plugin: Conquest's config replaces the
workflow's `plugins` block without it, and `NXF_PLUGINS_ALLOWED` leaves it
out. Only the config's `plugins` block is replaced: a plugin that the
workflow's script includes (`include { ... } from 'plugin/<id>'`) still
starts where `NXF_PLUGINS_ALLOWED` names it, in the version Nextflow
picks, not the one the workflow's config declares. That is how workflows
use the other allowed plugins, such as nf-schema. For nf-co2footprint, a
run with a preset has the pinned version started already, and a run
without one isn't allowed it.

The runner image of `docker/nf-ga4gh-eoc/` carries the plugin, checked
against a SHA-512 pinned in its Dockerfile. The regular runner images
don't, as their plugins live in `/.nextflow`, which runner pods replace
with an empty volume.

## Task Resource Control

All supported engines dispatch work through TES, so users control CPU, memory,
and disk for each task pod directly in their workflow. Nextflow uses process
directives (`cpus`, `memory`, `disk`); WDL uses task runtime attributes such as
`cpu`, `memory`, `disks`/`disk`, and `docker`; Snakemake uses rule resources
(`cpus`, `mem_gb`, `disk_gb`). The engine plugin translates these to TES
resource fields, and Conquest maps them to Kubernetes resource requests/limits.

A task policy layer fills in defaults when omitted (1 CPU, 2 GB RAM, 8 GB
disk) and enforces platform-level floors and ceilings. Task memory is floored
at 128 MiB by default (`CONQUEST_TASK_MIN_RAM_GB`): workflows compute memory
from input sizes, and a container can't start under a few MiB. See
`CONQUEST_TASK_DEFAULT_*`, `CONQUEST_TASK_MIN_*`, and `CONQUEST_TASK_MAX_*`
in [`internal/config/config.go`](internal/config/config.go).

These resources apply to the executor container. The task pod's helper init
containers (`copy-tools`, `stage-in`) get none by default, so a namespace
LimitRange, if any, fills them in. Where a ResourceQuota requires requests or
limits on every container and no LimitRange provides them, the API server
refuses such pods (`must specify limits.cpu for: copy-tools,stage-in`): set
`CONQUEST_TASK_HELPER_RESOURCES` to JSON in the shape of a container's
`resources`, e.g.
`{"requests":{"cpu":"100m","memory":"128Mi"},"limits":{"cpu":"500m","memory":"256Mi"}}`
(chart: `conquest.taskHelperResources`; the chart's `migrate` init container
takes `conquest.migration.resources`, the objectfs CSI driver containers
`objectfs.resources`). Conquest refuses to start if the value
isn't valid (only `cpu`, `memory` and `ephemeral-storage` are accepted).

## Workspace Modes

Controls how the runner pod and task pods share (or don't share) a filesystem.

| Mode          | Volume Type          | Shared Filesystem | Notes                                                                                                     |
|---------------|----------------------|-------------------|-----------------------------------------------------------------------------------------------------------|
| `objectfs`    | S3 via FUSE          | Yes               | Run workspace is an S3 prefix mounted into every pod. No block storage needed. See below.                  |
| `pvc` + `RWX` | PVC (ReadWriteMany)  | Yes               | Requires NFS or a similar StorageClass.                                                                   |
| `pvc` + `RWO` | PVC (ReadWriteOnce)  | Yes               | Good fallback when NFS isn't available. Co-locates tasks on the same node as the runner via pod affinity. |
| `emptydir`    | Kubernetes emptyDir  | No                | Each task stages inputs from S3 and uploads outputs back to S3 independently. Works for Nextflow, Snakemake 8+ and WDL (each WDL task's inputs, command and work directory go through S3, and the work directory is downloaded back to the runner for miniwdl). The mode for federated runs. |

```bash
CONQUEST_WORKSPACE_MODE=objectfs     # "emptydir", "pvc", or "objectfs"
CONQUEST_WORKSPACE_ACCESS_MODE=RWX   # "RWX" or "RWO" (pvc only)
CONQUEST_WORKSPACE_SIZE=10Gi
```

In `emptydir` mode, a WDL task maps its inputs to container paths in sorted
order, and names files written by `write_lines()` and the other `write_*`
functions after the first 16 hex digits of their content's SHA-256 instead of
their random temporary names. So a repeated task whose inputs come from the
same places gets the same container paths in every run. The S3 URLs of its
inputs still differ: they lie under the run's prefix, an input that another
task produced keeps that task's URL, and an input from outside the run that
several tasks share is reused from the prefix of a task that uploaded it
earlier (tasks running at the same time may each upload it).

### `objectfs` — S3 as the workspace filesystem

`objectfs` gives the runner and every task pod one shared POSIX filesystem
that *is* an S3 prefix. It needs no NFS, no RWX StorageClass and no block
storage, which makes it the mode that works on clusters where the other
shared options are unavailable.

**How it is put together.** Conquest creates a static `PersistentVolume` per
run whose `volumeHandle` is the run's own S3 prefix, plus a matching PVC:

```
/workspace/results/a.bam
  -> s3://<bucket>/v1/workflow-runs/<runID>/workspace/results/a.bam
```

The mount is performed by [GeeseFS][geesefs] (Apache 2.0) through the
[Yandex S3 CSI driver][csi-s3] (Apache 2.0). Both are implementation detail:
the only user-facing surface is `CONQUEST_WORKSPACE_MODE=objectfs`.

The layout is deliberately transparent — one object per file, human-readable
keys, no chunking or opaque metadata store. Anything written through the
mount can be read with `mc`, the AWS SDK or the MinIO console, and anything
uploaded by other means appears in the mount. This is why JuiceFS and
similar chunk-plus-metadata designs were rejected despite better POSIX
fidelity.

**Mount options and why each is required** (`internal/backend/k8s/workspace.go`):

| Flag | Why |
|---|---|
| `--no-systemd` | Talos has no systemd; GeeseFS must not try to register a unit. |
| `--dir-mode 0777` / `--file-mode 0666` | Fallback modes for objects with no stored mode. |
| `--enable-perms` | Stores real modes as `x-amz-meta-mode`. Without it `chmod()` is silently discarded and executable bits on `bin/` scripts are lost. |
| `--enable-mtime` | Preserves mtime. Without it miniwdl dies in `bump_atime` with `EPERM`, and Snakemake's mtime-driven DAG logic is unreliable. |
| `--enable-specials` | Enables named pipes. GeeseFS only auto-enables this for endpoints containing `yandex`, so it must be explicit on MinIO. Without it STAR cannot create its FIFO and every `STAR_ALIGN` task fails. |

The last three all carry the same upstream caveat — they need the S3 backend
to return `UserMetadata` in listings. MinIO does; verified by round-tripping
mode, mtime and file type across a remount, at no measurable listing cost.

Conquest also clears the process `umask` in the runner and in every task
executor when the workspace is shared (`internal/sharedfs`). The runner is
typically root while task images often run as a non-root UID; with the
default `umask 022` the runner's files land `0644`/`0755` and tasks get
`EACCES`. See that package for the full reasoning.

**Known limitations.** These are properties of S3-backed FUSE, not bugs:

- No hard links (`ENOTSUP`). Harmless here — the WDL runner sets
  `output_hardlinks = false`, so miniwdl uses symlinks, which do work.
- No "invisible" deleted files: unlinking a file that is still open yields
  `ESTALE`, so `tempfile.NamedTemporaryFile(delete=True)` patterns break.
- Concurrent writes to the same object from multiple pods are unsafe.
- Advisory locks (`flock`, `fcntl` `F_SETLK`) are handled locally by the
  kernel per mount, so they serialise within a pod but not across pods.

**Cleanup.** When a run reaches a terminal state Conquest deletes the run's
Jobs, then the PVC and PV. **S3 objects are deliberately retained** — data
lifecycle is separate from workspace lifecycle. The Job deletion has to come
first: `pvc-protection` blocks PVC deletion while any Pod still *references*
the claim, including Pods that have already completed.

[geesefs]: https://github.com/yandex-cloud/geesefs
[csi-s3]: https://github.com/yandex-cloud/k8s-csi-s3

## Pod Security

Runner and task pods satisfy the [restricted Pod Security Standard][pss] by
default (`CONQUEST_POD_SECURITY=restricted`), so Conquest runs in namespaces
labelled `pod-security.kubernetes.io/enforce=restricted`. Every container runs
as `CONQUEST_POD_RUN_AS_USER`:`CONQUEST_POD_RUN_AS_GROUP` (default
`1000:1000`, also the pod `fsGroup`) with seccomp `RuntimeDefault`, no
privilege escalation and all capabilities dropped.

Executor images therefore run as that UID, not the `USER` they declare. This
is the same model as nf-core's docker profile (`-u $(id -u):$(id -g)`), which
nf-core modules are built to run under. Tools that need root, or write to a
root-owned `$HOME`, will fail. Set `CONQUEST_POD_SECURITY=baseline` to let executors run as their
image's user (often root) on clusters that allow it.

Snakemake has a separate task image, `conquest-smk-9.17.3-task`: the runner
image (`docker/smk-runner/Dockerfile`, target `task`) as root, for tasks on
remote TES servers, which stage task files as their own user and run executors
as the image's user. Conquest's own task pods run as
`CONQUEST_POD_RUN_AS_USER` under `restricted` regardless; the runner image
stays non-root (UID 1000), like Conquest's other images.

Set `CONQUEST_SNAKEMAKE_TASK_IMAGE` (chart: `conquest.snakemakeTaskImage`,
the default) and any `CONQUEST_SNAKEMAKE_TASK_IMAGES` entry to a task image,
never to the runner image: as UID 1000, a Snakemake task fails with
`EXECUTOR_ERROR` on remote TES servers that stage its files as root and give
it no group-writable volume, while it works on Conquest's own pods and on
other servers, so runs routed across several servers fail only now and
then. Without a task image, Conquest falls back to the runner image.
Snakemake 7 runs every job in its runner pod and needs no task image.

The Snakemake images (runner, task and Snakemake 7 runner) are also ready for
OpenShift, which starts a container as an arbitrary UID from the namespace's
range with GID 0, whatever `USER` says (the `restricted-v2` SCC). They keep
`USER 1000:1000` and give group 0 the owner's permissions (`chmod g=u`) on
`/workspace`, `/opt/conda` (conda environments and package cache) and the home
directory (`HOME=/home/conquest`), so any UID in group 0 can write there. CI
checks it for each of these images (`docker run --user 12345:0 ...`: write to
those paths, create a conda environment directory, run `conda` and
`snakemake`). Extending it to a derived image: make what it writes to
group-writable the same way. The group-0 write access covers all of `/opt/conda` (so that conda can install into it), as the OpenShift pattern does. Merging this changes no deployment that pins
images by digest.

In both profiles, runner and task pods do not mount a ServiceAccount token.
Only the server talks to the Kubernetes API, so workflow code never holds
the Conquest ServiceAccount's rights to create and delete Jobs and PVCs.
`internal/backend/k8s/podsecurity_test.go` checks every generated pod against
the upstream Pod Security Admission checks.

Runner and task pods also run as a ServiceAccount of their own,
`CONQUEST_SERVICE_ACCOUNT` (default `conquest`, which is also the server
account's name in the chart's default values, so always set it; the chart
does). The chart creates one,
`<conquest.appname>-pods` (`conquest.podServiceAccount`), with no Role bound
and `automountServiceAccountToken: false`, and sets the variable to it, so
a token injected for the pods' account (e.g. by a mutating webhook keyed on
it) carries no rights. In the cluster, the server compares the setting with
its own account (from its token): if the pods would run as the server's
account, it refuses to start with per-run buckets (see
[Run buckets](#run-buckets)) and warns otherwise.

[pss]: https://kubernetes.io/docs/concepts/security/pod-security-standards/#restricted

## Storage Isolation

By default every task pod gets the bucket-wide S3 credentials: its stage-in
container and the filer that uploads outputs after the executor need them,
and the executor (the user's image and command) can read them too. Any task,
and so anyone who may submit a run, can then read and write every run's
objects.

With `CONQUEST_STORAGE_ISOLATION=true` (chart: `storageIsolation.enabled`),
task pods get no S3 credentials and no S3 endpoint. Each gets one capability
URL of the [storage gateway](#federation-remote-tes-endpoints), on Conquest's
in-cluster address, in `CONQUEST_TASK_STORAGE_URL`:

```
<CONQUEST_INTERNAL_BASE_URL>/storage/v1/t/<task ID>?cap=<token>
```

The executor (the user's code) can read this URL too; it reaches only what
the task itself may. The token is task-wide (see the format under
[Storage gateway](#federation-remote-tes-endpoints)). The filer reads
`/storage/v1/t/<task ID>/<bucket>/<key>?cap=<token>` and follows the `307` to an S3 URL
presigned for that object and method; a `GET` of a prefix URL (ending in `/`)
below a `DIRECTORY` input lists the keys there. What a task may reach is
decided from its stored TES request as for remote endpoints, and is bounded to
its run's root, `s3://<run's bucket>/<layout version>/workflow-runs/<run ID>/`
(see [Run buckets](#run-buckets)): a request that names another run's
objects gets `403`. The bound applies to the
tasks of remote endpoints with `s3_url_style: gateway` as well (endpoints with
their own access to the bucket are not bounded). URLs stop working shortly
after the task ends, at once when it or its run is canceled, and at the latest
at the gateway's maximum lifetime (see *Lifetimes* under
[Federation: Remote TES Endpoints](#federation-remote-tes-endpoints)).

- Needs `CONQUEST_STORAGE_GATEWAY_SECRET` (the chart reuses
  `storageGateway.existingSecret` or generates one) and the server's own S3
  credentials; `CONQUEST_STORAGE_GATEWAY_URL` is needed only for remote
  endpoints.
- Task pods run the filer of `CONQUEST_IMAGE` (the chart sets it to the
  server's image): it must be a release that reads the capability from the
  URL's query, as the server issues it.
- Task pods must reach Conquest's Service at `CONQUEST_INTERNAL_BASE_URL`
  (the chart sets it; its built-in default fits only the `services`
  namespace) and the presign endpoint: `CONQUEST_S3_PUBLIC_ENDPOINT` if set,
  else `CONQUEST_S3_ENDPOINT`.
- `s3://` inputs and outputs must lie below the run's root. Inputs elsewhere
  in the bucket (e.g. shared reference data) are refused; standalone TES
  tasks without a `conquest_run_id` tag reach only their own stub run's
  prefix. Listings answer at most 100000 keys (`413` beyond).
- The bound is only as strong as the task's run ID, which comes from the
  caller: the runner callback API (`/internal/runs/<run ID>/...`) and the
  `conquest_run_id` tag on the public TES API attach a task to a run. With
  `CONQUEST_RUNNER_SECRET` set (always with the chart), the callback API
  takes only the runner token of the run in its path (see
  [Runner callbacks](#runner-callbacks)); with authentication on, the tag
  attaches tasks only to the caller's own runs (see Run owners). Without
  them, isolation holds only where callers that can reach those APIs are
  trusted.
- The bound uses the current `CONQUEST_LAYOUT_VERSION`: drain runs before
  changing it.
- Task staging depends on Conquest being up: the filer retries connection
  errors and `429`/`5xx` for about a minute, so a restart or a rolling
  upgrade is fine, a longer outage fails the tasks that stage meanwhile.
- Uploads are single presigned `PUT`s, so S3's limit for one `PUT` applies to
  each output file (5 GiB on AWS and Ceph RGW by default).
- Not covered: runner pods. The engines read and write the run's work
  directory with their own S3 clients, so the runner still gets the
  credentials of its run's bucket (see [Run buckets](#run-buckets)), and
  workflow code that runs there (Nextflow scripts, Snakefiles) can read
  them.

### Run buckets

`CONQUEST_RUN_BUCKETS` (chart: `storageIsolation.runBuckets`) selects where
each run's objects live and which S3 credentials its runner pod gets
(`internal/runbucket`). Conquest asks for the run's bucket once the
request is valid; the run's root is `s3://<run's bucket>/<layout
version>/workflow-runs/<run ID>/`, and the runner gets the bucket's name and
the keys `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` of the run's
Secret, by `secretKeyRef`. An invalid request gets no bucket. If the run
fails after that but before it is stored, Conquest deletes the bucket
again; if storing the run fails, the bucket is kept (the run may have been
stored anyway), as is the bucket of a stored run whose runner fails to
start.

| Value              | Bucket of every run                   | Runner's credentials                        |
|--------------------|---------------------------------------|---------------------------------------------|
| `shared` (default) | `CONQUEST_S3_BUCKET`                  | `CONQUEST_STORAGE_SECRET_NAME`, bucket-wide |
| `obc`              | its own, from an ObjectBucketClaim    | the claim's Secret, only the run's bucket   |

With `shared`, workflow code in a runner can read and write every run's
objects in the bucket, as before. With `obc`, a runner's credentials reach
only its own run's bucket, and the object store enforces that.

#### `obc`: one ObjectBucketClaim per run

With `CONQUEST_RUN_BUCKETS=obc`, Conquest creates an ObjectBucketClaim
(`objectbucket.io/v1alpha1`, served by [Rook/Ceph][rook-obc] and other
[lib-bucket-provisioner][lbp] drivers) for each run:

```yaml
apiVersion: objectbucket.io/v1alpha1
kind: ObjectBucketClaim
metadata:
  name: conquest-run-<run ID>
  labels:
    conquest.io/run-id: <run ID>
    conquest.io/instance: <instance ID>   # this Conquest's, from its database
    app.kubernetes.io/managed-by: conquest
spec:
  generateBucketName: conquest-run-
  storageClassName: <CONQUEST_RUN_BUCKETS_OBC_STORAGE_CLASS>
  additionalConfig:                # only the quotas that are set
    maxSize: <CONQUEST_RUN_BUCKETS_OBC_MAX_SIZE>
    maxObjects: <CONQUEST_RUN_BUCKETS_OBC_MAX_OBJECTS>
```

The bucket provisioner creates the bucket, an object store user that may
reach only that bucket, and a Secret (`AWS_ACCESS_KEY_ID`,
`AWS_SECRET_ACCESS_KEY`) and a ConfigMap (`BUCKET_NAME`, …) named after the
claim. The run submission waits until the claim is `Bound`, at most
`CONQUEST_RUN_BUCKETS_OBC_BIND_TIMEOUT` (default and at most `20s`),
then takes the bucket's name from the ConfigMap and checks that the Secret
holds both keys. The WES request waits for this: every run submission
(`POST /ga4gh/wes/v1/runs`, body upload included) must end within 25 s,
so that its answer with the run ID is written within the server's 30 s
write timeout. The wait for the claim therefore also stops 5 s before
that, leaving the time to store the run and create its runner Job, and no
claim is created with less time left; a submission whose time ran out
stores no run. A claim in phase `Failed`, a timeout or an incomplete
Secret or ConfigMap fails the submission (`500`), and Conquest deletes the
claim again. The runner pod gets the claim's Secret by `secretKeyRef`; the
server reads it for its own reads and writes in the run's bucket.

Conquest adopts an existing claim of the same name only if it carries the
run's `conquest.io/run-id` label and isn't being deleted, and deletes only
claims with that label. Deleting a claim deletes its bucket if the
StorageClass's `reclaimPolicy` is `Delete`; Rook then deletes the bucket
with all its objects. Conquest deletes the claims of runs that fail
before they are stored (see above) and, with run retention on, the claims
of runs that ended longer ago than the retention period and the claims
left without a run (see [Run retention](#run-retention)). Without run
retention, the claims of stored runs stay. The `conquest.io/instance`
label (a random ID that the database makes once, table `instance`) tells
Conquests in one namespace apart: each looks for claims without a run
only among its own. Conquests that share a database share the ID, as
they share the runs.

Operator requirements:

- An ObjectBucketClaim StorageClass whose buckets are in the object store
  at `CONQUEST_S3_ENDPOINT`: runners and the server reach every run's
  bucket there (the ConfigMap's `BUCKET_HOST` is not used), and the
  storage gateway presigns for `CONQUEST_S3_PUBLIC_ENDPOINT` if set. Use
  `reclaimPolicy: Delete` so that a deleted claim takes its bucket along;
  with `Retain`, buckets and their data stay behind. Each run adds a
  bucket and an object store user: check the object store's limits.
- `CONQUEST_STORAGE_ISOLATION=true`, a workspace mode other than
  `objectfs`, `s3_url_style: gateway` for every remote endpoint, and
  `CONQUEST_S3_ENDPOINT` with the server's own S3 credentials (see below).
- Runner and task pods with a ServiceAccount of their own
  (`CONQUEST_SERVICE_ACCOUNT`, see [Pod Security](#pod-security)): the
  server refuses to start if they would run as its own account.
- RBAC: the server's ServiceAccount needs, in Conquest's namespace,
  `create`, `get`, `list` and `delete` on
  `objectbucketclaims.objectbucket.io` (`list` for run retention's sweep
  for claims without a run) and `get` on `secrets` and `configmaps` (the
  chart's Role has them with `obc`). RBAC can't limit `get` to a name
  prefix, so the server may read every Secret in the namespace; runner
  and task pods have no token, so workflow code can't. Give Conquest a
  namespace of its own, so that the server's account reaches no Secrets
  of other applications.

[rook-obc]: https://rook.io/docs/rook/latest/Storage-Configuration/Object-Storage-RGW/ceph-object-bucket-claim/
[lbp]: https://github.com/kube-object-storage/lib-bucket-provisioner

The server follows each run's bucket too. A run's bucket is the host of
its stored run root (`run_root_uri`), so a run keeps its bucket when the
setting changes, and runs from before the switch stay where they are. Runs
without a run root, such as the stub runs of standalone TES tasks, are in
`CONQUEST_S3_BUCKET`. The server reaches a run's objects with the run's
credentials (the provisioner's, kept in memory and never logged; for runs
in `CONQUEST_S3_BUCKET`, the server's own):

- WES: the outputs of WDL runs are read, and those of finished Nextflow and Snakemake runs listed, from the run's bucket, and the log
  URIs (`run_log.stdout`, task logs) name it (`CONQUEST_S3_BUCKET` if the
  run root can't be read); with run files on, responses carry their files
  URLs instead (see [Run files](#run-files)), which serve the objects from
  that bucket. Runs whose data was deleted (see
  [Run retention](#run-retention)) have neither.
- Storage gateway: each task gets only its run's bucket, other buckets
  (`CONQUEST_S3_BUCKET` included) get `403`; URLs are presigned, and
  directory inputs listed, with the run's credentials; with storage
  isolation, the directory inputs of tasks sent to remote endpoints are
  listed only below the run's root. If the run's bucket can't be found, the
  gateway answers `502`.
- Task routing: a task may go to a remote endpoint only with `s3://` inputs
  and outputs in its run's bucket (otherwise its route record says "not the
  run's bucket"); tasks of a run that can't be read, or whose run root names no
  bucket, stay local.

Task pods reach a run's own bucket only through the storage gateway, the
objectfs workspace mounts `CONQUEST_S3_BUCKET`, and remote endpoints with
`s3_url_style` `bucket` or `endpoint` use their own access to that bucket.
So the values that give runs their own buckets (`obc`) refuse to start
unless `CONQUEST_STORAGE_ISOLATION=true`, the workspace mode isn't
`objectfs`, every remote endpoint uses `s3_url_style: gateway`, and the
server has `CONQUEST_S3_ENDPOINT` and its own S3 credentials.

Whatever the value, runner and task pods get no ServiceAccount token
(`automountServiceAccountToken: false`, no projected token): only the
Conquest server talks to the Kubernetes API, so workflow code can't read
other Secrets in the namespace. A runner pod gets no Secret but its own
run's. Task pods get no Secret at all with storage isolation; without it,
they get the bucket-wide `CONQUEST_STORAGE_SECRET_NAME`. Tests in
`internal/backend/k8s` (`runbucket_test.go`) hold this for every engine,
workspace mode and pod security profile.

### Run retention

`CONQUEST_RUN_RETENTION` (chart: `runRetention`), a Go duration such as
`720h` (30 days), deletes each run's data automatically once the run has
been in a terminal state (`COMPLETE`, `EXECUTOR_ERROR`, `SYSTEM_ERROR`,
`CANCELED`, `PREEMPTED`) for longer than that (`internal/retention`). It
is off by default (empty or `0`): nothing is deleted. It needs
`CONQUEST_S3_ENDPOINT` and the server's own S3 credentials. Operators run
nothing by hand.

Every server replica runs the sweep; a lease in the database (table
`leases`) lets one replica at a time sweep, every 15 minutes (the first
sweep right after the start). For each run that ended before now minus the
retention period and still has its data, oldest first, the sweep deletes

1. the run's remaining runner and task Jobs and its workspace (PVC, and
   the PV of `objectfs`), as the run reconciler does when the run ends;
2. the run's data, wherever the run is (see Run buckets: a run keeps its
   bucket when `CONQUEST_RUN_BUCKETS` changes):
   - a run in `CONQUEST_S3_BUCKET` (`shared`, and runs from before a switch
     to `obc`): every object below its run root
     (`<layout version>/workflow-runs/<run ID>/`), and nothing else; the
     bucket stays;
   - a run in its own bucket (`obc`): its ObjectBucketClaim. With the
     StorageClass's `reclaimPolicy: Delete`, the bucket provisioner then
     deletes the bucket with all its objects (Rook deletes non-empty
     buckets) and the bucket's user; with `Retain`, the bucket stays;
3. and records the time in the run's `data_deleted_at`.

A step that fails leaves the run as it is, and the next sweep tries again
(every step can be repeated). A run whose bucket is neither
`CONQUEST_S3_BUCKET` nor one that `obc` makes (for example after
`CONQUEST_S3_BUCKET` was renamed) is never recorded as deleted: each
sweep logs that it can't place the run's data, before it touches the
cluster. A run in a `conquest-run-*` bucket counts as done once its claim
is gone from Conquest's namespace: so don't give `CONQUEST_S3_BUCKET` a
name starting with `conquest-run-`, and keep Conquest in its namespace
while runs there have their own buckets (claims left in an old namespace
are neither found nor deleted). The sweep deletes the current versions
of objects only, so `CONQUEST_S3_BUCKET` must not have versioning turned
on, or older versions of run data stay.

The run itself stays: it lists as before, `GET /runs/{run_id}` answers `200` with its state, times and request but
without `outputs` and `run_log.stdout`, and the run's and its tasks' logs
(`GET /runs/{run_id}/tasks`, `/tasks/{task_id}`) carry no log URI but a
`system_logs` entry saying that the run's data was deleted, and when.
TES tasks keep what the database holds (state, exit codes, logs read from
pods); their `s3://` inputs and outputs below the run root are gone.

With `obc`, the sweep also deletes claims without a run: claims of this
Conquest (label `conquest.io/instance`), older than one hour, whose run
was never stored (a submission that failed after the claim was made and
whose clean-up failed too, or a server that stopped in between) or whose
run's data is recorded as deleted already. Claims made before this label
existed are not among them; their runs' claims are still deleted with
their runs' data.

## GA4GH APIs

Conquest implements both GA4GH v1.1 specifications.

**WES** is the external-facing API for submitting and managing workflow runs:

| Endpoint                               | Method | Description                |
|----------------------------------------|--------|----------------------------|
| `/ga4gh/wes/v1/service-info`           | GET    | Service info + state counts|
| `/ga4gh/wes/v1/runs`                   | POST   | Submit a workflow run      |
| `/ga4gh/wes/v1/runs`                   | GET    | List runs (paginated)      |
| `/ga4gh/wes/v1/runs/{id}`              | GET    | Full run log               |
| `/ga4gh/wes/v1/runs/{id}/status`       | GET    | Run state only             |
| `/ga4gh/wes/v1/runs/{id}/cancel`       | POST   | Cancel a run               |
| `/ga4gh/wes/v1/runs/{id}/tasks`        | GET    | List tasks for a run       |
| `/ga4gh/wes/v1/runs/{id}/tasks/{tid}`  | GET    | Get task details           |
| `/ga4gh/wes/v1/runs/{id}/files/{key}`  | GET    | A log or output: redirect or URL as JSON |

**TES** is used internally by the workflow runners, but also exposed publicly:

| Endpoint                               | Method | Description     |
|----------------------------------------|--------|-----------------|
| `/ga4gh/tes/v1/tasks`                  | POST   | Create a task   |
| `/ga4gh/tes/v1/tasks`                  | GET    | List tasks      |
| `/ga4gh/tes/v1/tasks/{id}`             | GET    | Get task        |
| `/ga4gh/tes/v1/tasks/{id}:cancel`      | POST   | Cancel a task   |

Conquest manages the full task lifecycle — data staging, resource allocation,
state tracking, and log capture. The workflow engine submits tasks; Conquest
handles the rest.

### Run owners

Every run can record the caller that created it (`runs.owner`, migration
000009; package `internal/ownership`). When a request's context is scoped to
an owner, new runs are stamped with that owner, and the repository returns
only that owner's runs and their tasks: another owner's run or task, or one
created without an owner, reads as not found. A context without an owner is
unscoped and sees every run, as before. With authentication on (below), each
API request is scoped to its caller; with it off, nothing sets an owner and
Conquest behaves as before. Only reads are scoped: writes address a
run or task that a scoped read has returned, and aggregates (the state
counts in `service-info`) and internal callers (reconcilers, the dispatcher,
the runner callback API) stay unscoped. A public TES task that names a run
in the tag `conquest_run_id` is refused with 404 unless the caller can read
that run.

### Authentication

Off by default: the APIs are open, as before, and the server logs a warning
at startup. With `CONQUEST_AUTH_ENABLED=true`, every request to the public
WES and TES routes needs an OAuth 2.0 access token in an
`Authorization: Bearer` header (package `internal/auth`). Probes, the runner
callback API (`/internal/runs/...`, which takes runner tokens instead, see
[Runner callbacks](#runner-callbacks)) and the storage gateway are not
affected. `service-info` stays open unless
`CONQUEST_AUTH_SERVICE_INFO_PUBLIC=false`; a token sent there is ignored.

A token is accepted when:

- it is a JWT signed with an allowed asymmetric algorithm (default RS256,
  ES256; never `none` or HMAC) by a key of the issuer it names; `iss` must
  equal a configured issuer exactly, and keys come only from that issuer's
  key set (`jwks_uri`, or discovered from
  `<issuer>/.well-known/openid-configuration`);
- its `typ` header is `at+jwt` or `application/at+jwt` (RFC 9068, any
  case), which refuses ID tokens;
- `exp` is present and not past, `nbf` and `iat` are not in the future
  (with `clock_skew_seconds` leeway), and `sub` is set;
- its audience fits the caller: a **service client** (its `client_id` is
  listed under the issuer's `service_clients` and `sub == client_id`) must
  present `aud` equal to its own client ID only; any other token is a user
  token, and its `aud` must contain one of the issuer's `audiences` (the
  client IDs of the front ends whose tokens Conquest accepts). A token whose
  `sub` is a listed client ID without being that client's own token is
  refused.

The caller owns the runs it creates, as `<iss>|<sub>` (see Run owners), and
sees only those. Failures answer 401 with `WWW-Authenticate: Bearer` (no
token) or `Bearer error="invalid_token"`; the cause is logged, never the
token. Tokens must name their key (`kid`); keys marked for encryption
(`use: enc`) are not used. If an issuer's discovery document or key set
can't be fetched, requests answer 503 (also while the first fetch is in
progress) and the fetch is retried 10 seconds after the failed attempt.
An unknown key ID refetches the key set at most once a minute; within that
minute, further unknown key IDs are refused at once (401), so a burst of
tokens with made-up key IDs can delay the pickup of a rotated key by up to a
minute.

The issuers live in a YAML file (`CONQUEST_AUTH_CONFIG`, default
`/etc/conquest/auth/config.yaml`); unknown keys are refused, and the server
does not start with an invalid file:

```yaml
issuers:
  - url: https://login.aai.lifescience-ri.eu/oidc/  # exactly as in iss
    # jwks_uri: https://...                        # default: discovery
    # userinfo_uri: https://...                    # default: discovery
    audiences: [<front-end client ID>]             # required
    service_clients:                               # optional
      - client_id: <client ID>
create:                     # who may create runs and tasks (below)
  entitlements: [<entitlement>]               # exact values
  entitlement_claim: eduperson_entitlement    # default
algorithms: [RS256, ES256]  # default
clock_skew_seconds: 60      # default
timeout_seconds: 10         # default and maximum; discovery, key set and userinfo requests
```

Issuer, key set and userinfo URLs must use https (plain http only to a
loopback host), also after redirects, and issuer URLs must not contain `|`
(it separates issuer and subject in run owners). Tokens must carry `exp`,
`iat` and `sub`.

#### Who may create runs and tasks

Creating a run (`POST /ga4gh/wes/v1/runs`) or a task through the public
TES API (`POST /ga4gh/tes/v1/tasks`) needs, besides a valid token, one of:

- the caller is a listed **service client** using its own token (as
  above): it may create without an entitlement;
- the caller is a **user** whose entitlements contain one of
  `create.entitlements`. Conquest asks the issuer's userinfo endpoint
  (`userinfo_uri`, or `userinfo_endpoint` from discovery) with the
  request's own token, and reads the claim `create.entitlement_claim`
  (a list of strings or one string). Values are compared as exact strings,
  never as prefixes; the userinfo `sub` must equal the token's `sub`.

Any other caller with a valid token is refused with 403. That includes a
client that isn't listed (`sub == client_id`; the issuer isn't asked for
it) whose token passes validation because its `aud` contains one of the
issuer's `audiences`; otherwise its token fails validation already (401).
Without
`create.entitlements`, only listed service clients create. The server
doesn't start if neither entitlements nor service clients are configured,
since nobody could create runs.

Only creates check entitlements: listing, reading and cancelling own runs
and tasks need a valid token only, so a caller whose entitlement is revoked
keeps access to the runs they created, and an outage of the userinfo
endpoint doesn't block them. Nothing is cached: every create asks the
userinfo endpoint again, so a revoked entitlement takes effect on the next
create. Answers:

- 403 (body `forbidden`, the reason only in the log): no configured
  entitlement, or a token of a client that isn't listed;
- 401 with `WWW-Authenticate: Bearer error="invalid_token"`: the userinfo
  endpoint refuses the token (401 or 403), or its `sub` is missing or
  differs from the token's;
- 503: the userinfo endpoint can't be reached, times out
  (`timeout_seconds`), answers anything else than 200 with a single JSON
  object of at most 1 MiB,
  or isn't configured and can't be discovered (retried 10 seconds after a
  failed discovery). The userinfo request follows no redirects (a 3xx
  answers 503), so the user's token goes only to the userinfo endpoint.

Userinfo discovery is separate from the key set and happens on the first
create, so its failure never affects reads.

The entitlements must be ones the issuer releases at userinfo for the
front ends' clients (an IdP may release them only there, not in access
tokens).

With the Helm chart, set `auth.enabled` and `auth.config` (see
[Securing a deployment with the chart](#securing-a-deployment-with-the-chart)).

Upgrading: runs created before authentication have no owner and are no
longer visible through the API (operators can still inspect and delete them
in PostgreSQL). Drain active runs before switching authentication on, so
that no run straddles the change. Authentication needs
`CONQUEST_RUNNER_SECRET` (see [Runner callbacks](#runner-callbacks)): the
server refuses to start with `CONQUEST_AUTH_ENABLED=true` without it.

Upgrading from a version without the create rule: an auth config needs
`create.entitlements` or at least one service client, or the server
doesn't start; until then, any authenticated caller could create. Replicas
still running the old version accept creates by any authenticated caller
until they are replaced, so with more than one replica, roll out with
the Deployment strategy `Recreate` (or scale to one first).

### Runner callbacks

Workflow runners submit, poll and cancel their tasks on the runner callback
API, `/internal/runs/<run ID>/ga4gh/tes/v1/...` (package
`internal/runnerauth`). With `CONQUEST_RUNNER_SECRET` set (at least 32
bytes; the chart always sets it):

- Each run has its own runner token, `HMAC-SHA256(secret, "runner:" + run
  ID)` in hex. Conquest derives it when it starts the runner Job and gives
  it to the runner as `CONQUEST_RUNNER_TOKEN`; it is stored nowhere.
- Every callback, `service-info` included, needs `Authorization: Bearer
  <runner token>` of the run in its path (compared in constant time), else
  `401`. User and service tokens are not accepted there. Once the run is
  terminal its token is refused (`401`); a missing run is `404`.
- Getting or cancelling a task of another run through a run's path is
  `404`, as is any task ID that doesn't exist.
- The engines send the token on every call: Nextflow through nf-ga4gh's
  `tes.oauthToken` in a second config file in the runner pod's own `/tmp`
  (never in the workspace, which task pods and, in `objectfs` mode, S3
  clients can read), Snakemake and miniwdl through Conquest's plugins
  (py-tes `token`).

So on the callback API, a runner, and workflow code running next to it
(which can read the token in the runner pod), can act on its own run only.
That holds for the server as a whole only with authentication on
(`CONQUEST_AUTH_ENABLED=true`): otherwise the open public TES API on the
same port still reaches every run (`conquest_run_id` tag, cancel by task
ID). The token is in the runner Job's spec: who can read Jobs in the
namespace can act on active runs; runner pods don't mount a service
account token.

Without `CONQUEST_RUNNER_SECRET` the callback API stays open, as before, and
the server logs a warning: keep it off any public route and restrict
in-cluster access to the server's port with a NetworkPolicy where you can.
Either way, expose only `/ga4gh/wes/` (and the storage gateway if needed)
publicly.

Upgrading: runs started before the secret was set (or before it was
rotated) have no valid token, so their callbacks fail and the runs fail.
Runner images must come from a build that sends the token (this version
or later), including every per-version override
(`CONQUEST_NEXTFLOW_RUNNER_IMAGES` and the like, chart `*RunnerImages`):
older runners get `401` on their first callback.
Drain active runs before setting or rotating the secret, and roll out with
the Deployment strategy `Recreate` (any replica count: during a rolling
update, old and new pods would sign with different secrets). Changing the
Secret's data doesn't restart the pods: restart the Deployment after a
rotation (`kubectl rollout restart deployment/<name>`).

### Browser front ends (CORS)

Off by default. `CONQUEST_CORS_ALLOWED_ORIGINS` lists the exact origins
(`scheme://host[:port]`, without the default port, comma-separated;
chart: `cors.allowedOrigins`) of
web portals whose pages call the public WES and TES APIs directly (package
`internal/cors`). For those origins, responses carry
`Access-Control-Allow-Origin` (the caller's origin, with `Vary: Origin`),
and preflight requests (`OPTIONS` with `Access-Control-Request-Method`)
get `204` with methods `GET, POST, OPTIONS` and headers
`Authorization, Content-Type, Range, If-Range`, answered before
authentication, since browsers send them without the token. Other
responses to those origins expose `Content-Disposition`, `Content-Range`
and `ETag` to scripts (`Access-Control-Expose-Headers`; `Content-Length`
and `Content-Type` are readable anyway), for the inline mode of Run
files. A wildcard (`*`) is refused at startup, credentials (cookies) are
never allowed, and the runner callback
API and the storage gateway get no CORS headers. CORS only tells browsers
which pages may read the answers; it grants no access. With authentication
on, every request still needs its token, except `service-info` while it is
public (`CONQUEST_AUTH_SERVICE_INFO_PUBLIC`, default); with authentication
off, the APIs are open to every caller, browser or not.

### Service info

`GET /ga4gh/wes/v1/service-info` can carry the
[GA4GH service-info](https://github.com/ga4gh-discovery/ga4gh-service-info)
base fields, for registries that list services by them: set
`CONQUEST_SERVICE_INFO_ID` (reverse domain name), `_NAME`,
`_ORGANIZATION_NAME`, `_ORGANIZATION_URL` and `_VERSION` (required
together), and optionally `_DESCRIPTION`, `_CONTACT_URL`,
`_DOCUMENTATION_URL` and `_ENVIRONMENT` (chart: `serviceInfo.*`). The
answer then also has `type` `org.ga4gh:wes:1.1.0`. Unset (default), the
answer is as before, without these fields. The server refuses to start
with some but not all required fields set; the chart refuses to render.

### Run files

On by default (`CONQUEST_RUN_FILES`, chart `runFiles.enabled`; package
`internal/runfiles`), where the server reaches S3 (`CONQUEST_S3_ENDPOINT`)
and authentication is on (`CONQUEST_AUTH_ENABLED`): without it there are
no run owners to check, so the route stays off (and answers `404` to any
request that reaches it without an authenticated caller).
A run's logs and outputs live in its private bucket, so `s3://` URIs are of
no use to its callers. Instead, `GET
/ga4gh/wes/v1/runs/{run_id}/files/{key}` answers `302` with a redirect to
a URL presigned for exactly that object (or `200` with that URL as JSON,
see JSON mode below), valid for 5 minutes by default
(`CONQUEST_RUN_FILES_URL_EXPIRY`, chart `runFiles.urlExpiry`, at most `1h`;
a presigned URL can't be revoked; with `?inline=1`, the server sends the
object's bytes itself instead, see Inline mode below) and in the
run's own bucket (shared or per-run, see Run buckets), with
`Cache-Control: no-store`. `key` is relative to the run's root and must lie
below its `logs/` or `outputs/` prefix, each segment percent-encoded as
needed.

- **Run log while running:** runners upload the run log (`logs/run.log`,
  the engine's stdout and stderr) every 30 s while the engine runs, so
  `run_log.stdout` serves the log so far, about one interval behind while
  the uploads succeed, and once more when the engine exits, also when the
  runner is stopped; that last upload is authoritative (an interval upload
  still in flight may finish first, for up to 5 s, then it is cancelled;
  the last upload itself gives up after 15 s). Before the first upload, the route answers `404`.
  The interval is `CONQUEST_RUN_LOG_INTERVAL` (chart
  `runLog.interval`, a Go duration of at least `1s` such as `10s`;
  `0`: only at the end): each upload sends the whole log so far. The
  server refuses other values at startup and passes the setting to runner
  Jobs; a runner given an invalid value uses `30s`, and runner images
  from before this setting ignore it and upload at the end only, and
  runner images with it upload every `30s` unless the server passes
  another value. The uploads don't depend on run files: without them,
  `run_log.stdout` is the log's `s3://` URI, which grows the same way. A
  failed interval upload is logged by the runner and tried again at the
  next interval; one that takes longer than twice the interval (at least
  a minute) is cancelled, and until a later one succeeds the log served
  stays older. In a bucket with versioning, each upload leaves a version
  of the whole log behind: expire noncurrent versions with a lifecycle
  rule.
- **nf-co2footprint files:** for a run with an nf-co2footprint preset (see
  nf-co2footprint presets), the runner uploads the plugin's files from
  `/workspace/co2footprint/` to `outputs/co2footprint/`
  (`co2footprint_trace.txt`, `co2footprint_summary.txt`,
  `co2footprint_report.html`, `co2footprint_data.yaml`) when Nextflow
  exits, also after a failed run, after the run log's last upload (giving
  up after 2 minutes, or 5 s once the runner is stopped). These keys belong
  to the runner: they replace objects that the workflow published under the
  same names. When the runner is stopped, Nextflow is killed before the
  plugin finishes, so a stopped run gets at most a partial trace. As the
  run's own code (local processes) can write that folder, the runner reads
  only these names, never through a symlink (also not for the folder
  itself) and never from a FIFO or another non-regular file, and only files
  of at most 16 MiB; it logs and skips anything else. A failed upload
  doesn't change the run's outcome, and a file the plugin didn't write is
  missing from the outputs. The files are the run's own data, not attested:
  the run's code can change them, so they are no evidence for accounting.
- **Who:** the route sits with the WES API: the same authentication (no or
  an invalid token: `401`), ownership (another caller's run: `404`, see Run
  owners) and CORS as the run.
- **What:** only objects below `logs/` (run log, task logs) and `outputs/`
  (with federation also remote tasks' provenance and usage records, see
  Remote tasks in WES task logs and their provenance).
  Other keys (the run's request, its work tree), keys with empty, `.` or
  `..` segments, encoded slashes or backslashes, control characters
  (Unicode's included) or invalid UTF-8, prefixes (`.../`), objects that
  don't exist and runs whose data was deleted (Run retention) all answer
  `404`.
- **Responses:** WES responses name these objects by their files URL
  instead of `s3://`: `run_log.stdout`, each task log's `stdout` and
  `stderr` (where stored, see Task output below) and the files in
  `outputs` (see Run outputs below). Directory outputs (`.../`)
  keep their `s3://` URI. The URLs start with `CONQUEST_PUBLIC_URL` (chart
  `runFiles.publicURL`; default `CONQUEST_STORAGE_GATEWAY_URL`, the same
  server), or are paths on this server without one.
- **Where:** the presigned URLs name `CONQUEST_S3_PUBLIC_ENDPOINT` if set,
  else `CONQUEST_S3_ENDPOINT`, so callers must reach that endpoint.
  Browsers follow the redirect without the token; to read a file from a
  page's script (not only download it), the bucket must allow the page's
  origin (S3 CORS), or the page uses the JSON mode below; downloads by
  link or by a client outside the browser need nothing more.
- **Downloads, never rendered:** every presigned URL, from the redirect
  and from the JSON mode, carries signed response overrides, so the object
  store answers with `Content-Disposition: attachment; filename="<file
  name>"` and `Content-Type: application/octet-stream`, whatever type
  the object was stored with. A browser that opens the URL saves the file
  instead of rendering it, so an HTML or SVG output that a workflow wrote
  can't run script on the store's origin (generic-issues#202). The file
  name is the base name of the key, except for files that every task
  stores under the same base name, which get the run and task ID in front
  (generic-issues#211; the keys stay as they are):

  | Key (relative to the run's root) | File name |
  | --- | --- |
  | `outputs/provenance/<task ID>/attempt-<NNN>.json` | `<run ID>_<task ID>_provenance_attempt-<NNN>.json` |
  | `outputs/usage/<task ID>/attempt-<NNN>.json` | `<run ID>_<task ID>_usage_attempt-<NNN>.json` |
  | `logs/tasks/<task ID>/attempt-<NNN>/<file>` | `<run ID>_<task ID>_attempt-<NNN>_<file>` |

  The file name follows RFC 6266: a quoted string of printable ASCII
  (`"` and `\` escaped, other characters `_`), plus `filename*` (RFC
  8187) with the real UTF-8 name whenever a character was replaced.
  Names longer than 200 characters are shortened (an extension of up to 16 characters is
  kept, a longer one is cut with the rest), invalid UTF-8 becomes
  `_`, and an empty name becomes `download`. A script that reads the URL
  with `fetch()` gets the content as before. The S3 endpoint must honour
  the `response-content-disposition` and `response-content-type`
  parameters of presigned GETs (AWS S3 and MinIO do; check other stores
  once after deploying: a store that ignores them gives no error, it
  serves the file inline).
- **JSON mode, for browser clients:** a page can't send its token with a
  link, and its `fetch()` can't follow the redirect to S3 without CORS at
  the bucket. With `application/json` in `Accept` (with a `q` above `0`,
  whatever else it lists and ranks), the route makes the same checks and answers `200` instead of `302`, with
  `Cache-Control: no-store` and
  `{"url": "<presigned URL>", "expires_at": "<RFC 3339, UTC>"}`; the page
  then navigates to `url`, which needs no CORS. Errors stay the same
  (`401`, `404`, `500`, `502` with a WES error body). `expires_at` is in
  whole seconds and never later than the URL's own expiry. Without `application/json`
  in `Accept` (also `*/*` alone) the route redirects, as before; both
  answers carry `Vary: Accept`. A page on another origin reaches the route
  only if its origin is allowed (`CONQUEST_CORS_ALLOWED_ORIGINS`, see
  CORS), as for any WES call with a token.
- **Inline mode, for small files in browser clients:** a page's `fetch()`
  can't read the presigned URLs where the object store sends no CORS
  headers (generic-issues#206). With the query parameter `inline=1` (or
  `inline=true`; `0` and `false` mean the modes above, any other value or
  a repeated parameter is `400`, as is a query key, or an `inline` value,
  that isn't valid percent-encoding; checked before the token's owner and
  the run), e.g.
  `GET .../files/logs/run.log?inline=1` with the owner's token, the route
  makes the same checks (`401`, `404` as above) and the server reads the
  object itself, with the run's credentials, and answers with its bytes;
  `inline` wins over `Accept`. Answers:
  - `200` with the whole object, or `206` with one byte range when the
    request has `Range: bytes=<first>-<last>`, `bytes=<first>-` or
    `bytes=-<n>` (the last `n` bytes, e.g. a log's tail), with
    `Content-Range: bytes <first>-<last>/<size>`. Several ranges (also in
    several `Range` fields), other units, malformed ranges or an `If-Range`
    header get the whole object
    (`200`), as RFC 9110 allows, except an `If-Range` with the object's
    current `ETag` (sent with every answer with bytes), which keeps the
    range; a range past the end of the object is `416` with
    `Content-Range: bytes */<size>`.
  - `413` when the answer would hold more than
    `CONQUEST_RUN_FILES_INLINE_MAX_BYTES` bytes (chart
    `runFiles.inlineMaxBytes`; default `2097152`, 2 MiB; at most
    `16777216`, 16 MiB, as the server holds each answer in memory): ask for
    a range within the cap, or download the file by its presigned URL.
  - Headers: `Content-Type: application/octet-stream`,
    `X-Content-Type-Options: nosniff`,
    `Content-Security-Policy: sandbox; default-src 'none'`,
    `Content-Disposition` as for the presigned downloads above,
    `Cache-Control: no-store`, `Accept-Ranges: bytes`, `ETag` and
    `Content-Length`. So a browser never renders the bytes as a page on
    Conquest's origin; a script that wants to show HTML or SVG output must
    sandbox it itself (e.g. an `iframe` with `sandbox` and `srcdoc`).
  - The server reads the bytes in full before it answers, and reads only
    the version it checked (the object's ETag): a store error, a timeout
    (20 s) or an object that changed meanwhile is `502`, with no bytes of
    the object. All inline answers in flight together hold at most 64 MiB,
    those of one owner at most 16 MiB, and at most 64 inline requests run
    at once, whatever their size (checked before any store call); a
    request that doesn't fit gets `503` with `Retry-After: 1` (size the
    server's memory limit for that budget on top of its usual use).
    `413`, `416`, `502` and `503` carry a WES error body.
  - A page on another origin may send `Range` and `If-Range` and read
    `Content-Range`, `Content-Disposition` and `ETag` (see CORS).

**Run outputs** (`outputs` of `GET /runs/{run_id}`; its shape depends on
the engine, and only string values that name run objects become URLs):

- WDL runs: the workflow's outputs document, as miniwdl writes it
  (workflow-qualified names; values may be nested or not strings).
- Nextflow and Snakemake runs, once finished: the objects their workflows
  wrote below the run's outputs prefix (`<run root>outputs/`; the
  Snakemake runner gets it as `CONQUEST_OUTPUT_DIR_URI`), as an object
  of path relative to that prefix -> URL, e.g.
  `{"hello/world.txt": "https://.../files/outputs/hello/world.txt"}`.
  - The list is read from the bucket at each request, and the listing
    stops after the first 1000 objects below the prefix in path order
    (the response gives no sign of more; the server log does). Remote
    tasks' records don't count, but with them it reads at most 10000
    objects; the other exclusions below do count with the S3 store. It takes at most 10 s.
  - Left out: directory markers, remote tasks' provenance records under
    `provenance/`, their usage records
    (`usage/<task ID>/attempt-<NNN>.json`; other files below `usage/` are
    listed), and, with run files, keys the route can't serve (for example
    empty or `..` segments).
  - `outputs` stays empty while the run is running, without such objects,
    and after a failed listing (logged). While run retention deletes the
    run's data, the list can shrink between requests.

The route answers `GET` only (`HEAD`: `405`), as the presigned URLs are
signed for `GET`. When the object store fails (checking or reading the
object, or presigning its URL) or doesn't answer within 20 s, it answers
`502`, as the storage gateway does: the fault is upstream of Conquest, and
no redirect (or object bytes) is sent.

`CONQUEST_RUN_FILES=false` turns the route off, and responses name logs
and outputs by `s3://` URIs as before.

## Federation: Remote TES Endpoints

Conquest can send individual tasks to other GA4GH TES servers (Funnel, TESK,
Poiesis, proTES, another Conquest) instead of its own Kubernetes cluster.
Engines are unchanged: they still submit to Conquest's internal TES API, and
Conquest decides per task where the task runs. Without a federation config,
every task runs locally, as before.

```
Engine ──TES──> Conquest internal TES API
                       │
                RoutingBackend ──> local Kubernetes (default)
                       ├─────────> remote TES "funnel-a"
                       └─────────> remote TES "tesk-b"  ...
```

Enable it with chart values (`federation.enabled`, `federation.config`) or
`CONQUEST_FEDERATION_CONFIG=<file>`:

```yaml
gateway_id: conquest-prod            # Via header; requests carrying it are loops (508)
endpoints:
  - name: funnel-a
    url: https://funnel.example.org/v1   # tasks are created with POST <url>/tasks
    auth: {type: client_credentials, token_url: https://idp/token,
           client_id: conquest, client_secret_env: FUNNEL_A_SECRET}
    tes_version: "1.1"                   # "1.0" endpoints only get tasks 1.0 can express
    s3_url_style: endpoint               # Funnel: s3://<s3_host>/<bucket>/<key>
    s3_host: s3.example.org:443          # S3 as the endpoint reaches it
    optional_file_outputs: true          # missing FILE outputs are skipped, as locally
    data_classes: [public]               # run tag conquest.data_class must be listed
    client_selectable: true              # clients may pick it with a hint
    forward_run_tags: ["gateway.pipeline"]  # run tags copied onto its tasks (off by default)
    max_cpu_cores: 16
routing:
  client_hints: true
  rules:                                 # first match wins
    - name: qc-remote
      match: {engines: [nextflow], task_names: ["*:FASTQC (*"], run_tags: {site: eu}}
      backends: [funnel-a, local]        # in order; local is appended unless no_local_fallback
```

**How a task is routed** (the decision is stored with the task and shown in
the TES FULL view: `logs[0].metadata["conquest.backend"]` and a `route:`
system log line):

1. **Local only**: tasks of shared-workspace runs (`pvc`, `objectfs`) and
   tasks with inputs or outputs outside their run's bucket (see Run
   buckets). WDL runs in `emptydir` mode stage through S3 (see Workspace
   Modes) and can go remote.
2. **Rule**: the first matching rule gives the ordered backends.
3. **Hint**: tag `conquest.tes_backend` (`"funnel-a,local"`) on the task or
   the WES run narrows and reorders the rule's backends, or, without a rule,
   picks client-selectable endpoints. Snakemake rules set it with
   `resources: tes_backend="funnel-a"`.
4. **Eligibility**: an endpoint is dropped if the run's data class
   (`conquest.data_class`, default `unclassified`) isn't in its
   `data_classes`, the task exceeds its caps, or it's a TES 1.0 endpoint and
   the task uses 1.1 features (wildcard outputs, streamable inputs,
   ignore_error, backend_parameters).
5. **Submission**: backends are tried in order. The next one is tried only if
   an endpoint certainly refused (connection refused, 4xx, 503). If it may
   have created the task (timeout, other 5xx), the task fails instead of
   risking a second run.

**What forwarded tasks look like.** Conquest's own tags are removed and
`conquest_task_id` is added; S3 URLs are written in the endpoint's style;
Nextflow brace globs (`*{1,2}.fq.gz`) are expanded into plain wildcards, which
TES servers' glob implementations lack. For Nextflow tasks, TES 1.1 endpoints
are also asked for the control files the task writes next to its `.exitcode`
(for example `.command.env`, which nf-ga4gh doesn't declare), as Conquest's own
filer uploads them: `.command.[a-hj-qt-z]*`, which leaves out the task's
inputs `.command.sh`, `.command.run` and `.command.in`.

**Forwarding run tags.** By default, a forwarded task carries no tags of
its WES run: run tags only steer Conquest's own routing. An endpoint can
take some of them with `forward_run_tags`, glob patterns (as `task_names`,
Go's `path.Match`, so `*` and `?` never match `/`: `*` doesn't match
`example.org/route`) on run tag keys:

```yaml
endpoints:
  - name: gateway
    url: https://gateway.example.org/ga4gh/tes/v1
    forward_run_tags: ["gateway.pipeline"]
```

Every task of a run sent to that endpoint then carries the run's tags whose
keys match a pattern, e.g. a run started with the tag
`gateway.pipeline: locality` lets the TES gateway behind it route each task
with that choice. Conquest gives these tags no meaning of its own. Run tags
never overwrite other tags: the task's own tags (from the engine) come
first, and the endpoint's `tags` and `conquest_task_id` always win.
Conquest's own run tags (`conquest_*`, `conquest.*`, e.g.
`conquest.data_class`) are never forwarded, whatever the patterns. Tasks
that run locally are unchanged. Forward only keys the endpoint expects
(a broad pattern such as `gateway.*` would also let submitters set, for
example, `gateway.backends` where the endpoint has no `tags` of its own):
run tags are set by whoever starts the run, so the endpoint must check
them (e.g. which routing choices that user may make) as it checks any
client's tags.

**Storage gateway: no S3 credentials at remote sites.** With
`s3_url_style: gateway` (chart: `storageGateway.*`), a forwarded task's S3
URLs become capability URLs on Conquest itself:

```
<storageGateway.publicURL>/storage/v1/t/<task ID>/<bucket>/<key>?cap=<token>
```

The capability is in the query, never in the path: TES filers (tesk-core,
Poiesis) already leave the query out of their log lines, and keep it when
they derive the URLs of files below `DIRECTORY` and wildcard outputs. Each
input and output entry of a task gets a token of its own, bound to that
entry and one direction:

- an input's token allows `GET` and `HEAD` of its object (`FILE`) or of the
  keys below its URL (`DIRECTORY`; directory inputs are expanded into one
  `FILE` input per object, since HTTP can't list, so each object gets its
  own token);
- an output's token allows `PUT` of its object (`FILE`, also when sent as a
  single-file wildcard on its directory's URL with `optional_file_outputs`)
  or of the keys below its URL (`DIRECTORY` and wildcard outputs); the
  output Conquest adds for Nextflow's control files covers the keys in its
  directory whose names start with `.command.`, which the task's scope
  narrows to `.command.[a-hj-qt-z]*` (see *What a task may write* below);
- an exact wildcard output, a wildcard that matches only one name, allows
  only `PUT` of that name below its URL, as a file or as a directory (the
  object `<key>/<name>` and the keys below `<key>/<name>/`), not of the
  other keys below its URL. nf-ga4gh builds of this repository write
  outputs without a type this way (`index` becomes `inde[*x]`, with the work
  dir as URL and `path_prefix`; see `docker/nf-ga4gh-eoc/README.md`).
  Conquest takes a wildcard as exact only if it has a `path_prefix`
  without glob characters, its `path` lies below that `path_prefix`, and
  the rest of the `path` consists of literal characters and
  single-character bracket expressions (`[x]`, where x is an ASCII letter,
  digit or underscore, `*`, `?` or `[`), with exactly one `[*c]` (c an ASCII
  letter, digit or underscore) in its last segment. Anything else, including
  brace groups, backslashes, other bracket expressions, `.` and `..`
  segments and a URL without a key, is a genuine wildcard and keeps the
  token for the keys below its URL. `[*c]` matches a literal `*` too: a
  task that also writes such a file (`inde*`) fails, since the TES server's
  upload of it gets `403`.

A token used for another entry or in the other direction gets `403`; a
tampered or forged one, or one of an unknown or expired key, gets `404`, as
an unknown task does. On top of its token, a request must stay within the
task's stored request (see *What a task may write* below). The token is

```
<key ID>.<grant>.<base64url(object)>.<base64url(HMAC-SHA256)>
```

where the grant is `r` (read) or `w` (write), followed by `p` for a prefix,
`n` for a name prefix or `o` for an object and the keys below it (exact
wildcards), the object is `<bucket>/<key>` (a prefix ends in
`/`; a name prefix is `<bucket>/<directory>/<name prefix>`), and the HMAC covers
the task ID, the grant and the object (`t` with no object is the task-wide
grant of Conquest's own task pods). Tokens carry nothing secret but the
HMAC; anyone who holds one can use it until it stops working.

A request to one is answered with `307` to an S3 URL presigned at that
moment for that object and method, so URLs can't expire while a task waits
in a remote queue. URLs stop working shortly after the task ends (see
*Lifetimes* below). Remote sites then need only to reach the gateway and
the presigned S3 endpoint (`storageGateway.s3PublicEndpoint`), and must
follow `307` on PUT: Funnel (since #1472), tesk-core (since #61) and
Poiesis (since #103) do. The
gateway works over plain HTTP, but the URLs are bearer capabilities: use
HTTPS outside trusted networks. Conquest's own task pods can use the gateway
too (see [Storage Isolation](#storage-isolation)).

*What a task may write.* Whatever its token, a task may write only:

- the key of a `FILE` output, and the keys below it (`<key>/...`), because
  engines declare outputs as `FILE` that turn out to be directories; a
  remote entry's token allows the key only;
- the keys below a `DIRECTORY` or wildcard output, or, for an exact
  wildcard, its one name;
- next to a declared `.exitcode`, Nextflow's control files
  (`.command.[a-hj-qt-z]*`).

It may never write the key of one of its own `FILE` inputs, whichever output
covers it: such a `PUT` gets `403`, also with spellings of the key that some
S3 stores take for the same object (`a//b`, `a\b`). Objects below a
`DIRECTORY` input aren't protected if an output covers them, since a retry
writes the outputs of the earlier attempt again. A TES server that uploads a
task's `FILE` inputs with its outputs therefore fails the task. Nextflow's
work directory holds the inputs `.command.sh` and `.command.run`, so at
remote endpoints this concerns wildcard outputs that match them:

- `path '.command.*'` and `path '.command*'` work: Conquest sends them to TES
  1.1 endpoints as `.command.[a-hj-qt-z]*`. Nextflow finds the inputs in its
  work directory;
- other patterns that name the leading dot, such as `path '.*'`, fail;
- `path '*'` fails on servers whose `*` matches a leading dot, as Go's does.
  Python's [`glob`](https://docs.python.org/3/library/glob.html), which TESK
  and Poiesis use, doesn't match one.

Conquest's own filer leaves the inputs out.

*A task can't name an object as both input and output.* Task creation
answers `400`, naming both entries, if a `FILE` or exact wildcard output has
the key of one of the task's `FILE` inputs, or a `DIRECTORY` output covers
one; with and without the gateway, for local and remote tasks. Genuine
wildcards aren't checked, as engines root them at directories that hold
inputs, nor outputs below a `DIRECTORY` input, where a retry finds the
outputs of the earlier attempt. This concerns:

- Snakemake rules with files in remote storage (`storage(...)`) that update a
  file in place (`before_update()` and `update()`), or whose `directory()`
  output contains one of their input files. Write to another place, or keep
  the files out of remote storage, where Conquest's executor plugin gives
  inputs and outputs keys of their own;
- Nextflow processes that declare one of the task's inputs by name, for
  example `path '.command.sh'`. Copy the file to another name in the script
  and declare that.

*Lifetimes.* Apart from revoking a refused submission attempt (see
*Submission attempts* below), capabilities can't be revoked one by one; the
state and age of their task, and the state of its run, decide how long they
work, and requests outside that get `410`:

- While the task is active, and for a grace period after it ends
  (`CONQUEST_STORAGE_GATEWAY_GRACE`, chart `storageGateway.grace`, default
  `10m`), for uploads racing the end-of-task report: every end but a
  cancel (`COMPLETE`, `EXECUTOR_ERROR`, `SYSTEM_ERROR`, `PREEMPTED`)
  keeps it.
- Canceling a task revokes its capabilities at once: `CANCELING` and
  `CANCELED` get no grace period.
- Canceling a run (`CANCELING`, `CANCELED`) revokes the capabilities of all
  its tasks at once, whatever the tasks' own states: they are canceled one by
  one after the run, and a task whose backend can't cancel it stays active.
  A request that the gateway is already answering when the cancel arrives may
  still get its redirect (see the presigned URLs below).
  Uploads and retries of the run's tasks that start after the cancel fail,
  with storage isolation those of Conquest's own task pods too. The workflow
  runner doesn't use the gateway: it has S3 credentials of its own and still
  uploads its log. Any other end of a run changes nothing for its tasks. If
  Conquest can't read the run's state, the request gets `502`, which
  Conquest's own filer retries.
- Whatever the task's state, its capabilities stop working at most
  `CONQUEST_STORAGE_GATEWAY_MAX_LIFETIME` after the task was created (chart
  `storageGateway.maxLifetime`, default `168h`, 7 days), also for a task
  that never ends at its endpoint. This is the upper bound of a capability's
  validity. A task that queues and runs longer loses access to its inputs
  and outputs (with storage isolation, the staging of Conquest's own task
  pods too) and fails: raise the setting for workloads with longer tasks.
- A presigned S3 URL that a redirect hands out stays valid for
  `CONQUEST_STORAGE_GATEWAY_PRESIGN_EXPIRY` (chart
  `storageGateway.presignExpiry`, default `15m`, from `1s` to `1h`), for GET
  and PUT alike, but never past the task's maximum lifetime (with less
  than a second of it left, the request gets `410`), whatever
  happens to the task or its run meanwhile: access can outlive a cancel by this
  long. S3 checks the expiry when a request starts, not when an upload
  ends, and remote filers follow the redirect at
  once, so the expiry only has to cover that round trip and the clock skew
  between Conquest and the object store. The default leaves room for both;
  where clocks are in sync, a shorter one (for example `2m`) narrows that
  window.

All three settings are Go durations (for example `30m`, `336h`) above
0 (`0` is refused; for almost no grace period, use `1s`).

*Submission attempts.* Each time routing offers a task to an endpoint, the
task gets a new submission attempt, recorded in the database before the
request leaves Conquest, and the URLs sent to that endpoint carry its number
in their token (`<key ID>.<grant>.<attempt>.<base64url(object)>.<base64url(HMAC-SHA256)>`,
the attempt in the HMAC too). They work only while that attempt is the
task's current one: when the endpoint refuses the task, routing revokes its
attempt before it tries the next candidate, and the refusing endpoint's URLs
get `410` at once rather than at the end of the task. If the revocation
can't be written, routing tries no other endpoint and the task is submitted
again later. The backend that took a task is recorded only for the current
attempt, and once it is, no new attempt begins for the task; a submission
overtaken by another (for example after a dispatcher's lease expired) is
canceled at its endpoint and its attempt revoked. An endpoint may stage
inputs as soon as it accepts a task, before Conquest has recorded that it
did: until then, the current attempt's URLs work for 3 minutes after it
began (the submission timeout of 2 minutes plus one to record the backend;
not configurable), and stop working after that if no backend was
recorded. An endpoint that answers
with an unknown outcome (a timeout, a `5xx` other than a refusal) keeps its
attempt, since it may run the task. Endpoints that fail over internally
(for example proTES, which offers a task to its next backend after one
refused it) hand the same URLs on: Conquest sees one attempt for them, so
route only to endpoints you trust with the task's data, and configure such
gateways to try one backend per request where they can.

*Access logs.* Ingress controllers and reverse proxies record the query
string in their access logs by default (for example ingress-nginx's
`$request` and Apache's `%r` include it). Anyone who can read
those logs can use the capabilities in them while their tasks run. Leave the
query out of the log format for `/storage/v1/t/` (for example log `$uri`
instead of `$request` in nginx), or restrict who reads those logs. Conquest's
own log lines name the task, method, bucket and key, never the capability.

*Key rotation.* The key ID names the secret that signed a token
(`CONQUEST_STORAGE_GATEWAY_KEY_ID`, chart `storageGateway.keyID`; by default
derived from the secret, so a new secret gets a new ID). To rotate the
secret without failing tasks in flight, set the new secret, and the old one
as `CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET` with the end of the overlap in
`CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL` (RFC 3339; chart
`storageGateway.previousSecret.existingSecret` and `.until`, and `.keyID` if
you set `storageGateway.keyID`). New tokens use the new secret; tokens of the
old one work until the overlap ends, then get `404`. Choose an overlap longer
than your longest task plus its time in remote queues, then remove the
previous secret. While the rotation rolls out, replicas that don't have the
new secret yet answer its tokens with `404`, and remote uploads routed to
them fail: replace the replicas at once (for example, the `Recreate`
strategy or a single replica) or rotate when no tasks are staging. With the chart's generated secret, copy its Secret
(`<chart fullname>-storage-gateway`) to a new name for `previousSecret.existingSecret`,
then delete the generated one so the next upgrade generates a new secret.

*Upgrading from the path format.* Before this format, URLs carried a
task-wide HMAC of the task ID in the path
(`/storage/v1/t/<task ID>/<HMAC>/<bucket>/<key>`). Tasks created before the
upgrade keep those URLs; `CONQUEST_STORAGE_GATEWAY_LEGACY_URLS` (chart
`storageGateway.legacyURLs`, default `true` for now) keeps accepting them,
signed with the current or, during the overlap, the previous secret. Set it
to `false` once those tasks have ended; a later release turns it off by
default. During a rolling upgrade, a replica of the earlier release answers
the new URLs with `404`. In order:

1. Upgrade the server and `CONQUEST_IMAGE` (the task pods' image) together,
   with `CONQUEST_STORAGE_GATEWAY_LEGACY_URLS=true` (the default).
2. Wait until the tasks created before the upgrade have ended (plus the
   gateway's grace period, `CONQUEST_STORAGE_GATEWAY_GRACE`, default 10
   minutes).
3. Set `CONQUEST_STORAGE_GATEWAY_LEGACY_URLS=false`.

*Upgrading to submission attempts.* The database migration (`000011`,
columns `tasks.cap_attempt` and `tasks.cap_attempt_at`) runs in the chart's
`migrate` init container (elsewhere, run `migrate up` before the new
release starts).
Tasks submitted before the upgrade keep their URLs without an attempt, which
work as before; tasks submitted after it get URLs with one, which a replica
of the earlier release answers with `404`. Upgrade with
`conquest.strategy: {type: Recreate}` (or a single replica), so that no old
replica serves the gateway while new URLs are in use. Rolling back (with the
down migration) fails the remote tasks submitted since the upgrade that are
still staging: roll back only when none are in flight.

**Naming the user a task is for.** Remote endpoints see Conquest's
credentials, not the user who started the run. A gateway that lets a trusted
client name the user, for accounting and audit, can be told who that is with
`on_behalf_of_header` (off by default), e.g. for proTES (from 0.8.0):

```yaml
endpoints:
  - name: protes
    url: https://protes.example.org/ga4gh/tes/v1
    auth: {type: client_credentials, token_url: https://idp/token,
           client_id: conquest, client_secret_env: PROTES_SECRET}
    on_behalf_of_header: X-On-Behalf-Of  # proTES: custom.controllers.post_task.on_behalf_of_header
    on_behalf_of_issuer: https://idp/    # issuer of Conquest's client at proTES, as in tokens' iss
```

Task creation (`POST /tasks`, no other request) then carries the subject of
the run's owner (see [Run owners](#run-owners): the `sub` claim, the part of
`<issuer>|<subject>` after the first `|`), verbatim. A subject is unique only
at its issuer, and proTES takes it as one at the issuer of Conquest's own
client there, so `on_behalf_of_issuer` is required and only owners at
exactly that issuer are named. Tasks of runs without an owner
(authentication off, or runs created before it) carry no header. The name
must be an HTTP header name without `_`, and neither a header Conquest sets
(`Authorization`, `Accept`, `Via`, ...) nor one in `headers` (which may no
longer set `Accept` either: Conquest overwrote it). Owners at other issuers,
and subjects proTES would refuse (empty, surrounding spaces, characters
other than printable ASCII, over 1024 bytes), aren't named: the task is
submitted without the header, so it counts as Conquest's own at the
gateway, and Conquest logs a warning with the endpoint, task and run IDs
(never the subject). Runs that a service client started with its own token
are named too, with the client's subject: the run's owner is the client.

On the gateway, Conquest's service client must be allowed to act for users
(proTES: `on_behalf_of: true` for the client, and the same header name in
`custom.controllers.post_task.on_behalf_of_header`); otherwise it answers
`403`, and Conquest treats the task as refused by that endpoint (the next
backend is tried). proTES then stores the user with the task (`acting_for`)
and passes it on as `submitter.sub` to TES instances that get the
submitter's identity; Conquest stays the task's owner there.

What this discloses: the user's subject, a personal identifier (even if
pseudonymous), to the endpoint and, through it, to the TES instances it
passes the identity to. Switch it on only where you may disclose it to them
for accounting and audit, and name them and that purpose in your privacy
notice.

**Requirements on remote sites** (none of these can be expressed in TES):

- Access to Conquest's objects: through the storage gateway, or else read and
  write access to Conquest's bucket configured on the remote side (not with
  per-run buckets, see Run buckets). Through the gateway, the remote filer
  must keep the URL's query (`?cap=`) when it derives the URLs of files below
  `DIRECTORY` and wildcard outputs: checked in the code of tesk-core and
  Poiesis, unchecked for Funnel.
- Executor images pullable from there (Conquest's Snakemake task image too).
- Files staged so the executor's image user can write next to them:
  Conquest's Snakemake task image runs as root for that reason (see Pod
  Security); its runner image (UID 1000) fails as a task image there.

Verified on 2026-11-06 with Funnel develop `a3be3b20` and TESK 1.1.0 /
tesk-core v0.10.6: `nextflow-io/hello` and `snakemake-hello-world` on each
endpoint, and nf-core/methylseq 4.2.0 split across local, Funnel and TESK.
TESK implements TES 1.0: Conquest doesn't send it tasks with wildcard
outputs (most nf-core processes), and Nextflow tasks with optional or `env`
outputs fail there, so route only simple Nextflow processes and Snakemake
jobs to TES 1.0 endpoints.

### Remote tasks in WES task logs and their provenance

With federation, the WES task logs (`GET /ga4gh/wes/v1/runs/{run_id}/tasks`,
`/tasks/{task_id}`) say where each task runs. WES 1.1 task logs have no
field for a task's state or endpoint, so they go into `system_logs`:

- `tes_uri`: for a task sent to a remote endpoint, the remote task's URL,
  `<endpoint url>/tasks/<remote task ID>` (the configured `url`, without
  query or fragment; credentials are never in it). It says where the task
  ran; the run's owner can't read it there, as Conquest owns the task at
  the endpoint. Local tasks keep Conquest's own TES path. A task that no
  backend took (its submission failed, or it waits for one) and a task at
  an endpoint that is no longer configured have no `tes_uri`.
- `system_logs`: `state: <TES state>`, `endpoint: <name>` (`local` for the
  local backend, `none` while no backend has taken the task),
  `remote task: <ID>`, `reason: <reason>` and `endpoint log: <line>` (see
  Why a task failed below), the provenance and usage lines below, and
  `executor logs not stored: <reason>` (see Task output below).
- `stdout`, `stderr`: the task's output, where it was stored (see Task
  output below); empty otherwise, so they never name a missing object.

**Why a task failed** (with federation, as the other lines above): a task
that ends in `SYSTEM_ERROR` or `EXECUTOR_ERROR` can say why in its
`system_logs`:

- `reason: <reason>`: why Conquest ended the task, where it knows more
  than the state. A submission that failed says
  `reason: submission failed: endpoint <name> outcome unknown: HTTP <status>`
  (or `refused`; `no response` when no answer came; `endpoint <name>
  not reached` when Conquest could not prepare, authorize or send the
  request), and after retries
  `reason: submission failed after <n> attempts: no backend accepted the
  task: endpoint <name> refused: HTTP <status>; …`. A routing rule that
  leaves no backend, a remote task that its endpoint no longer knows, an
  endpoint that stayed unreachable for `stale_after` and an endpoint that
  is no longer configured say so too. The reason names endpoints and HTTP
  statuses only: never endpoint addresses, response bodies or
  credentials. The full error goes to the server log and the task's
  state-change event; any other submission error says `internal error`.
- `endpoint log: <line>`: the system logs of the task's last attempt at
  its endpoint (`logs[].system_logs` of the endpoint's `FULL` view, the
  last 10 lines, each cut to 500 characters), where TES implementations
  say why a task failed (e.g. a pod that couldn't be scheduled, an image
  that couldn't be pulled). Conquest reads them when it sees the task
  end, so tasks that complete show them as well. They are the endpoint's
  own text, shown as the endpoint gave it (not filtered): the endpoint
  gives them to Conquest as the task's owner there.

Local tasks (the Kubernetes backend) get a `reason:` line only when their
submission fails; their stdout and stderr aren't stored either (see Task
output below).

**Task output** (on by default, `CONQUEST_TASK_LOGS`, chart
`taskLogs.enabled`; package `internal/tasklogs`): when the reconciler
sees a remote task end, it reads the task in the endpoint's `FULL` view,
which reports each executor's `stdout` and `stderr` (`logs[].logs[]`) of
each attempt. Conquest stores the last attempt's non-empty streams under
the run's logs, at
`logs/tasks/<task ID>/attempt-<NNN>/executor-<n>.stdout.log` and
`.stderr.log` (`<NNN>` is Conquest's attempt), and the task log's
`stdout` and `stderr` name the last executor's stored streams by their
run-files URL. Other
executors' streams are stored under their own keys, which run files
serve as well.

- **What endpoints report** (from their sources, not checked live):
  proTES passes on its backend's task logs. TESK reports the executor
  pod's log, both streams together, as `stdout` and leaves `stderr`
  empty. Poiesis reports the last 64 KiB of the container log as
  `stdout`, or of the executor's `stdout` and `stderr` files where the
  task names them. TES leaves these fields to the implementation (only
  a head or tail, or even a URL in place of the content); Conquest stores
  them as given. It reads at most 4 MiB of a response: if the
  `FULL` view is larger, it takes the task's state and exit code from the
  `BASIC` view, which leaves out the output and the endpoint's system
  logs, stores no output, and the task log says `executor logs not
  stored: endpoint's task too large to read`.
- **WDL tasks:** the miniwdl plugin writes each stream of the task's
  command to its file, which WDL's `stdout()` and `stderr()` read, and to
  the executor's own stream (with `tee`), so endpoints report them too.
  The command's exit status is kept; a task whose command succeeded fails
  if a stream file can't be written in full. Task images need `bash` (as
  before) and `tee` (coreutils or BusyBox). A background process that a
  task command leaves running with its output not redirected keeps the
  task running until it ends (`daemon >/dev/null 2>&1 &` avoids that). A
  very chatty task can exceed the 4 MiB Conquest reads of a `FULL` view
  (see above): its output is then not stored, while `stdout()` and
  `stderr()` still work. A task that ends in `EXECUTOR_ERROR` fails with
  the exit code of the last executor that has one, in the task's last
  task log, so executors a gateway adds before the task's own (for
  example, a setup or a decryption step) don't hide it; if there is no
  exit code there, or it is 0, the task fails with 1.
- **No output, no harm:** a stream the endpoint leaves empty is neither
  stored nor named. A store that fails (run storage unavailable, run
  data deleted) leaves the run as it is; the task log says
  `executor logs not stored: <reason>` (a reason only; the cause goes to
  the server log) and names what was stored before the failure. Storing
  takes at most 10 s, which the reconciler waits for, before it fetches
  the provenance and usage records (so up to 20 s per ended task
  together).
- **When:** the output is stored right after the reconciler stores the
  task's final state, so a task can show its final state up to about
  10 s before its `stdout` and `stderr` are named (as with provenance).
- **Best effort:** the output is stored once, when the reconciler sees
  the task end. If the server stops in between, or storing the task's
  details fails (database error), the task log names no output and says
  nothing; the server log has the cause. Provenance has the same limit.
- Local tasks (the Kubernetes backend) report no output this way, so
  their task logs have no `stdout` or `stderr`.
- **Off:** `CONQUEST_TASK_LOGS=false` stores nothing more; stored output
  stays named. Without `CONQUEST_S3_ENDPOINT` or without run files it is
  off too, as for provenance.

**Provenance** (on by default, `CONQUEST_TASK_PROVENANCE`, chart
`taskProvenance.enabled`; package `internal/provenance`): Conquest sends
remote tasks with its own credentials, so it owns them at the endpoint,
not the run's owner. A gateway such as proTES shows a task's provenance
(its routing and backend attempts) to the task's owner only. So when a
remote task ends, Conquest reads the endpoint's record
(`GET <endpoint url>/tasks/<remote task ID>/provenance`, with the
credentials it sent the task with) and stores it as JSON under the run's
outputs, at `outputs/provenance/<task ID>/attempt-<NNN>.json`. The run's
owner then reads it through run files (see Run files), and the task log
says `provenance: <files URL>`. Nobody else gets it: neither at the
endpoint, where only Conquest owns the task, nor here.

- **No record, no harm:** an endpoint without provenance (`404`, `405`,
  `501`, e.g. TESK or Funnel), a refusal (other `4xx`), a body that isn't
  JSON, a record of 4 MiB or more, or a store that fails leaves the run as
  it is; the task log says
  `provenance not attached: <reason>` (a reason only; the cause, e.g. a
  network error, goes to the server log). A missing answer, `429` or
  another `5xx` is retried once; the fetch and the store take at most
  10 s, which the reconciler waits for, as it waits for each status
  lookup.
- **When:** the record is fetched when the reconciler sees the task end,
  right after it stores the final state, so a run can show its final state
  a few seconds before its tasks' records and log lines are there. Tasks
  that end otherwise, e.g. cancelled with their run, get no record and no
  note. If storing the task's details fails (database error), the record
  is stored but not named in the task log; the server logs it.
- The `provenance:` line needs run files (see Run files), the only route
  that checks the run's owner; without it, no line.
- **Digest:** the task log also says `provenance sha256: <hex>`, the
  SHA-256 of the record as Conquest stored it, kept in Conquest's database
  with the task. A run's own workflow code can write the run's bucket, so
  it could change the stored object; a client that compares the object's
  SHA-256 with this line knows that it reads what Conquest stored. The line
  follows the `provenance:` line and appears only with it. Records stored
  before this line existed have none.
- **Lifetime:** the copy is the record at the time the task ended, and it
  is deleted with the run's data (see Run retention).
- **Off:** `CONQUEST_TASK_PROVENANCE=false` stops fetching records; task
  logs still name the remote task. Without `CONQUEST_S3_ENDPOINT` there is
  no run storage to write to, and without run files (off, or no
  authentication) owners couldn't read the records, so it is off too.
- Tasks that ended before the upgrade to a version with provenance have no
  record and no note.

**Usage** (on by default, `CONQUEST_TASK_USAGE`, chart
`taskUsage.enabled`): in the same way, Conquest reads the endpoint's record
of the resources that a remote task used
(`GET <endpoint url>/tasks/<remote task ID>/usage`, a proTES extension that
is expected in proTES 0.11.0; 0.10.0 doesn't have it) and stores it at
`outputs/usage/<task ID>/attempt-<NNN>.json`; the task log says
`usage: <files URL>`. The record is stored as the endpoint gives it. With
proTES that is the task's run time, the requested CPU cores, RAM and disk
times the run time, and, where the gateway is set up for it, an estimate of
the energy and emissions: allocations, not measurements.

What is said of provenance above applies, except:

- **Endpoints without usage** (`404`, `405`, `501`) leave no note in the
  task log, only a debug message in the server log. proTES also answers
  `404` while its accounting is off. Other failures are noted as
  `usage not attached: <reason>`.
- A record must name the remote task (`task_id`), so that no other JSON
  answer is stored as its usage.
- Its digest line is `usage sha256: <hex>`.
- Provenance is fetched first, then usage; the 10 s limit covers both, so
  usage doesn't make a task's end take longer than that. If provenance
  uses it up, usage is not attached (`endpoint unreachable`).
- **Personal data:** proTES' record names the task's owner there
  (`user_id`: Conquest's client) and the user that Conquest ran the task
  for (`acting_for`), if Conquest names users to the endpoint. Only the
  run's owner can read the stored record; mind it when passing it on.

## Adapter Architecture

Engine support is pluggable. Each engine implements a `RunAdapter` interface
and registers itself in a `Registry` at startup.

```go
type RunAdapter interface {
    Name() string
    PrepareRun(runID string, req SubmissionRequest, layout storage.Layout) (*PreparedRun, error)
}
```

When a workflow is submitted, the controller looks up the adapter by engine
name. The adapter handles everything engine-specific: resolving the workflow
source, selecting the right runner image, building CLI arguments, and
generating config files. The rest of the system — controller, K8s backends,
reconcilers, storage layout — works the same regardless of engine.

Adding a new engine means implementing this interface and registering it.

## State Machine

Runs and tasks follow the GA4GH v1.1 state model:

```
QUEUED --> INITIALIZING --> RUNNING --> COMPLETE
                                   --> EXECUTOR_ERROR
                                   --> SYSTEM_ERROR
                                   --> CANCELING --> CANCELED   (runs)
                                   --> CANCELED                (tasks)
```

Runs pass through `CANCELING` before `CANCELED` to cascade cancellation to
their tasks. Tasks go directly to `CANCELED` — the K8s Job is deleted
immediately. Transitions are enforced in code; invalid transitions return an
error.

### Task dispatch

Creating a TES task stores it as `QUEUED` and answers at once. A background
dispatcher then claims the task, routes it, submits it to its backend and
moves it to `INITIALIZING`; the reconciler follows it from there. A slow
remote endpoint, or a Kubernetes API that times out, therefore delays tasks
instead of failing the requests that create them, which workflow engines treat
as fatal.

- **Retries:** a submission that certainly created nothing (the Kubernetes API
  failed, or every candidate endpoint refused) is retried. The delay starts at
  2s and doubles up to 1 min, for `CONQUEST_DISPATCH_MAX_ATTEMPTS` attempts
  (about 15 minutes); then the task is `SYSTEM_ERROR`. A submission that may
  have created the task (an endpoint's answer was lost) is not retried, so
  that the task never runs twice.
- **Idempotent local submission:** Kubernetes Jobs are named after the task,
  so a retried submission adopts a Job that an earlier attempt created.
- **Several servers:** dispatchers claim tasks with `FOR UPDATE SKIP LOCKED`
  and a lease, so several server replicas share the queue. A task whose
  dispatcher stops mid-submission is claimed again when its lease expires.
- **Cancellation:** cancelling a task that hasn't been dispatched needs no
  backend. If it is being submitted at that moment, the dispatcher cancels the
  submission when it finds the task `CANCELED`.
- **Workers:** `CONQUEST_DISPATCH_WORKERS` submissions run at once, so one slow
  endpoint doesn't hold up tasks bound elsewhere.
- **Timeout:** a submission, routing included, gives up after 2 minutes,
  dispatched or not; the storage gateway's submit window builds on it (see
  *Submission attempts* under Storage gateway).

`CONQUEST_ASYNC_DISPATCH=false` restores submitting before answering.

## Testing

Tests use Go's standard `testing` package with no third-party frameworks. All
test doubles — stubs, fakes, recorders — are hand-written and live alongside
the code they test.

~180 test functions across 14 packages covering state machine transitions, K8s
job spec generation, workspace strategies, task policy enforcement, storage
layout paths, adapter logic, reconciler behavior, and more.

```bash
make test          # go test -v -race -count=1 ./...
make test-short    # go test -short -race ./...
```

The PostgreSQL repository tests carry the build tag `integration` and need a
migrated database; without `CONQUEST_TEST_POSTGRES_DSN` they skip. CI runs
them in the `Integration tests` job, which also rolls the newest migration
back and forth. Locally, with
[migrate](https://github.com/golang-migrate/migrate) installed:

```bash
export CONQUEST_TEST_POSTGRES_DSN=postgres://...
migrate -path migrations -database "$CONQUEST_TEST_POSTGRES_DSN" up
go test -tags integration ./internal/repository/pg/
```

The storage isolation tests (`internal/isolation`, same build tag) need an S3
server that checks signatures and skip without `CONQUEST_TEST_S3_ENDPOINT`;
CI runs them against SeaweedFS in the `Storage integration test` job (see the
comment at the top of `internal/isolation/s3_integration_test.go`). Its
configuration (`internal/isolation/testdata/s3.json`) has two more
identities, each allowed only its own bucket, for the run bucket test.

The `obc` provisioner is tested against a fake Kubernetes API with a stub
bucket provisioner that binds claims and creates their Secret and
ConfigMap (`internal/runbucket/obc_test.go`); no test runs a real
ObjectBucketClaim provisioner.

Run retention's sweep is tested with a fake clock, an in-memory run store
and lease table, and fake provisioners (`internal/retention`); the
retention queries and leases against PostgreSQL
(`internal/repository/pg/retention_integration_test.go`), and the deletion
of a run's objects in the shared bucket against SeaweedFS
(`internal/isolation/retention_integration_test.go`).

The chart's render tests (`deploy/chart_test.go`) run `helm template`; they
skip without `helm` on the `PATH`, except in CI (`CI=true`).

## Configuration

All settings come from environment variables with the `CONQUEST_` prefix.
No config files.

| Variable                            | Default              | Description                       |
|-------------------------------------|----------------------|-----------------------------------|
| `CONQUEST_HTTP_ADDR`                | `:8080`              | Server listen address             |
| `CONQUEST_POSTGRES_DSN`             | —                    | Postgres connection string        |
| `CONQUEST_S3_BUCKET`                | `conquest-workflows` | Object storage bucket             |
| `CONQUEST_S3_ENDPOINT`              | —                    | S3 / MinIO endpoint               |
| `CONQUEST_K8S_NAMESPACE`            | `conquest`           | Kubernetes namespace for Jobs     |
| `CONQUEST_AUTH_ENABLED`             | `false`              | Require bearer tokens             |
| `CONQUEST_AUTH_SERVICE_INFO_PUBLIC` | `true`               | Open `service-info` with auth on  |
| `CONQUEST_AUTH_CONFIG`              | see Authentication   | Issuers, audiences, create rule (YAML) |
| `CONQUEST_WORKSPACE_MODE`           | `emptydir`           | `emptydir`, `pvc`, or `objectfs`  |
| `CONQUEST_WORKSPACE_ACCESS_MODE`    | `RWX`                | `RWX` or `RWO` (when mode=pvc)     |
| `CONQUEST_WORKSPACE_SIZE`           | `10Gi`               | PVC / objectfs volume size        |
| `CONQUEST_OBJECTFS_CSI_SECRET_NAME` | `csi-s3-secret`      | S3 creds for the FUSE mount       |
| `CONQUEST_POD_SECURITY`             | `restricted`         | `restricted` or `baseline`        |
| `CONQUEST_POD_RUN_AS_USER`          | `1000`               | UID for runner/task containers    |
| `CONQUEST_POD_RUN_AS_GROUP`         | `1000`               | GID and fsGroup for those pods    |
| `CONQUEST_TASK_HELPER_RESOURCES`    | —                    | Task init container resources     |
| `CONQUEST_STORAGE_ISOLATION`        | `false`              | No S3 credentials in task pods (see Storage Isolation) |
| `CONQUEST_RUN_BUCKETS`              | `shared`             | Each run's bucket and runner credentials (see Run buckets) |
| `CONQUEST_RUN_BUCKETS_OBC_STORAGE_CLASS` | —               | StorageClass of the run buckets' claims (required with `obc`) |
| `CONQUEST_RUN_BUCKETS_OBC_MAX_SIZE` | —                    | Size quota of each run bucket, e.g. `10Gi` (`obc`) |
| `CONQUEST_RUN_BUCKETS_OBC_MAX_OBJECTS` | —                 | Object quota of each run bucket (`obc`) |
| `CONQUEST_RUN_BUCKETS_OBC_BIND_TIMEOUT` | `20s`            | Wait for a run's claim to be Bound, at most `20s` (`obc`) |
| `CONQUEST_RUN_RETENTION`            | — (off)              | Delete a run's data this long after it ended, e.g. `720h` (see Run retention) |
| `CONQUEST_SERVICE_ACCOUNT`          | `conquest`           | ServiceAccount of runner and task pods; never the server's, so override the default (the chart does; see Pod Security) |
| `CONQUEST_STORAGE_GATEWAY_SECRET`   | —                    | Signs storage gateway URLs (>= 32 bytes) |
| `CONQUEST_STORAGE_GATEWAY_KEY_ID`   | derived from the secret | Names the secret in the capabilities it signs (see Storage gateway) |
| `CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET` | —             | The replaced secret, accepted until the end of the overlap (see Storage gateway) |
| `CONQUEST_STORAGE_GATEWAY_PREVIOUS_KEY_ID` | derived from the previous secret | Names the previous secret |
| `CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL` | —       | End of the overlap, RFC 3339 (required with the previous secret) |
| `CONQUEST_STORAGE_GATEWAY_LEGACY_URLS` | `true`            | Also accept gateway URLs of the path format of earlier releases (see Storage gateway) |
| `CONQUEST_STORAGE_GATEWAY_PRESIGN_EXPIRY` | `15m`          | Validity of the presigned URLs of gateway redirects, `1s` to `1h` (see Storage gateway) |
| `CONQUEST_STORAGE_GATEWAY_GRACE`    | `10m`                | How long a task's gateway URLs work after it ends; none after a cancel of the task or its run (see Storage gateway) |
| `CONQUEST_STORAGE_GATEWAY_MAX_LIFETIME` | `168h`           | How long after a task was created its gateway URLs work at most, whatever its state (see Storage gateway) |
| `CONQUEST_RUNNER_SECRET`            | —                    | Derives runner tokens (>= 32 bytes; see Runner callbacks) |
| `CONQUEST_CORS_ALLOWED_ORIGINS`     | —                    | Exact origins of browser front ends (see CORS) |
| `CONQUEST_RUN_FILES`                | `true`               | Serve run logs and outputs (see Run files) |
| `CONQUEST_PUBLIC_URL`               | storage gateway URL  | Base URL of run file URLs (see Run files) |
| `CONQUEST_RUN_FILES_URL_EXPIRY`     | `5m`                 | Validity of presigned run file URLs, at most `1h` (see Run files) |
| `CONQUEST_RUN_LOG_INTERVAL`         | `30s`                | How often runners upload the run log while the engine runs, at least `1s`; `0`: only at the end (see Run files) |
| `CONQUEST_RUN_FILES_INLINE_MAX_BYTES` | `2097152` (2 MiB)  | Largest run file or byte range served inline, at most `16777216` (see Run files) |
| `CONQUEST_TASK_PROVENANCE`          | `true`               | Store remote tasks' provenance under their runs' outputs (see Remote tasks in WES task logs and their provenance) |
| `CONQUEST_TASK_USAGE`               | `true`               | Store remote tasks' usage under their runs' outputs (see Remote tasks in WES task logs and their provenance) |
| `CONQUEST_TASK_LOGS`                | `true`               | Store tasks' executor stdout and stderr under their runs' logs (see Remote tasks in WES task logs and their provenance) |
| `CONQUEST_NEXTFLOW_CO2FOOTPRINT`    | `false`              | Allow nf-co2footprint for runs with a preset, where the runner image carries it (see nf-co2footprint presets) |
| `CONQUEST_NEXTFLOW_CO2FOOTPRINT_PRESETS` | (none)          | nf-co2footprint presets that runs pick by name, a JSON object (see nf-co2footprint presets) |
| `CONQUEST_SERVICE_INFO_*`           | —                    | GA4GH service-info base fields (see Service info) |
| `CONQUEST_RECONCILER_INTERVAL`      | `5s`                 | How often reconcilers poll K8s    |
| `CONQUEST_ASYNC_DISPATCH`           | `true`               | Submit TES tasks in the background |
| `CONQUEST_DISPATCH_WORKERS`         | `8`                  | Task submissions in parallel      |
| `CONQUEST_DISPATCH_MAX_ATTEMPTS`    | `20`                 | Submissions per task before SYSTEM_ERROR |
| `CONQUEST_RUNNER_IMAGE`             | —                    | Default Nextflow runner image     |
| `CONQUEST_WDL_RUNNER_IMAGE`         | —                    | Default WDL runner image          |
| `CONQUEST_SNAKEMAKE_RUNNER_IMAGE`   | —                    | Default Snakemake runner image    |
| `CONQUEST_SNAKEMAKE_TASK_IMAGE`     | — (runner image)     | Default Snakemake task image (see Pod Security) |
| `CONQUEST_SNAKEMAKE_TASK_IMAGES`    | —                    | Task images per Snakemake version (JSON) |

See [`internal/config/config.go`](internal/config/config.go) for the full list.

## Development

```bash
make build         # go build ./...
make test          # Run all tests
make fmt           # gofmt
make lint          # go vet
make tidy          # go mod tidy
```

## Deployment

Docker images and a Helm chart:

```bash
make docker-server          # Server image
make docker-nf-runner-all   # All Nextflow runner images (4 versions)
make docker-wdl-runner      # WDL runner image
make docker-smk-runner-all  # All Snakemake runner images (2 versions)
make docker-all             # Everything
```

The Helm chart at `deploy/charts/conquest/` includes RBAC, init-container DB
migrations, health probes, and a non-root security context.

### Securing a deployment with the chart

Token authentication and storage isolation are off by default; turn them
on for any deployment that others can reach. Runner callbacks are always
authenticated.

- **Token authentication** (see Authentication): `auth.enabled: true` sets
  `CONQUEST_AUTH_ENABLED`, `auth.serviceInfoPublic` (default `true`) sets
  `CONQUEST_AUTH_SERVICE_INFO_PUBLIC`, and `auth.config` is rendered
  verbatim (snake_case keys, as in the Authentication section) into the
  ConfigMap `<conquest.appname>-auth` (default `conquest-auth`), mounted at `/etc/conquest/auth/config.yaml`
  (`CONQUEST_AUTH_CONFIG`). A checksum annotation restarts the server when
  the config changes. `auth.config.issuers` is required when enabled
  (`helm template` fails without it), and the server refuses to start
  without `create.entitlements` or at least one service client.
- **Runner callbacks** (see Runner callbacks): always authenticated. The
  chart generates the Secret `<fullname>-runner` (default `conquest-runner`, key
  `runner-secret`) once and keeps it across upgrades, or uses
  `runner.existingSecret` (same key, at least 32 bytes). Where the chart is
  rendered without cluster access (`helm template`, Argo CD, `--dry-run`),
  every render generates a new secret, which fails the active runs: set
  `runner.existingSecret` there.
- **Storage isolation** (see Storage Isolation): `storageIsolation.enabled:
  true` keeps S3 credentials out of task pods.
  Runner pods still get the bucket-wide S3 credentials with
  `storageIsolation.runBuckets: shared` (the default, see Run buckets):
  workflow code in a runner can read and write every run's objects in the
  bucket. Where the cluster has an ObjectBucketClaim provisioner (e.g.
  Rook/Ceph), set `storageIsolation.runBuckets: obc` and
  `storageIsolation.obc.storageClassName` (optional: `maxSize`,
  `maxObjects`, `bindTimeout`): each run gets its own bucket, and its
  runner only that bucket's credentials; the chart adds the Role rules
  (see obc), and rendering fails without storage isolation, without a
  storage class or with the objectfs workspace. With `shared`, let only
  trusted callers create runs (`create.entitlements`), process only data
  that isn't sensitive, and tell users about this limit.
- **Run retention** (see Run retention): `runRetention` (e.g. `720h`)
  deletes each run's data, and with `obc` its bucket, once the run ended
  longer ago; empty (the default) deletes nothing. Tell users how long
  their outputs stay.
- **Pods' ServiceAccount** (see Pod Security): the chart creates
  `<conquest.appname>-pods` (default `conquest-pods`), without Role and
  token, and runs runner and task pods as it (`conquest.podServiceAccount`;
  `conquest.env.CONQUEST_SERVICE_ACCOUNT` overrides it). Rendering fails
  if the pods' account would be the server's.
- **Browser front ends and registries**: `cors.allowedOrigins` (exact
  origins, see CORS) and `serviceInfo.*` (see Service info) are empty by
  default.
- **Run files** (see Run files): on by default (`runFiles.enabled`); set
  `runFiles.publicURL` to the address WES callers use (default
  `storageGateway.publicURL` with the gateway), and
  `storageGateway.s3PublicEndpoint` to an S3 address they reach;
  `runFiles.urlExpiry` shortens or lengthens the presigned URLs (default
  `5m`, at most `1h`); `runFiles.inlineMaxBytes` caps the inline answers
  (default 2 MiB, at most 16 MiB).
- **Task provenance** (with federation; see Remote tasks in WES task
  logs and their provenance): on by default (`taskProvenance.enabled`);
  remote tasks' provenance records go to their run owners through run
  files only.
- **Task usage** (with federation; see there too): on by default
  (`taskUsage.enabled`); the same for remote tasks' usage records.
- **Task output** (with federation; see Remote tasks in WES task logs
  and their provenance): on by default (`taskLogs.enabled`); remote
  tasks' executor stdout and stderr go to their run owners through run
  files only.
- **Storage gateway** (see Storage gateway): `storageGateway.legacyURLs`
  is `true` by default, so URLs of the earlier path format keep working;
  set it to `false` once the tasks created before the upgrade have ended.
  Leave the query out of access logs for `/storage/v1/t/`, or restrict
  who reads them.
  Capabilities work at most `storageGateway.maxLifetime` (default
  `168h`) after their task was created and stop at once when it or its
  run is canceled; lower `storageGateway.presignExpiry` (default `15m`)
  where clocks are in sync.
- **Routes**: the chart creates no Ingress or HTTPRoute. Route publicly
  only what callers outside the cluster need: `/ga4gh/wes/v1/` for
  workflow submitters and, with remote TES endpoints
  (`storageGateway.enabled`), the storage gateway's `/storage/v1/t/`.
  Keep `/ga4gh/tes/`, `/internal/` and the probes off public routes.

```yaml
auth:
  enabled: true
  config:
    issuers:
      - url: https://login.example.org/oidc/    # exactly as in iss
        audiences: [<front-end client ID>]
        service_clients:                        # optional
          - client_id: <client ID>
    create:
      entitlements: [<exact entitlement>]
storageIsolation:
  enabled: true
  runBuckets: obc                   # where the cluster has OBCs, else shared
  obc:
    storageClassName: <bucket StorageClass>   # e.g. a Rook object bucket class
    maxSize: 100Gi                  # optional per-run quota
runRetention: 720h                  # delete run data 30 days after the run ended
```

Upgrading: drain active runs before switching authentication on (see
Authentication) and before the first upgrade to a chart with runner
tokens (see Runner callbacks: runs started before fail), and set
`conquest.strategy: {type: Recreate}` for that upgrade: with the default
rolling update, old pods keep serving without authentication (or without
the new create rule) until they are replaced.
`storageIsolation.runBuckets` (`CONQUEST_RUN_BUCKETS`) defaults to
`shared`, which keeps every run in `CONQUEST_S3_BUCKET` as before: the
upgrade to a chart with this setting needs no step. The same holds for the
server following each run's bucket (outputs, log URIs, storage gateway):
with `shared`, that is `CONQUEST_S3_BUCKET` for every run.
Switching to `obc` needs no draining: runs from before the switch keep
their run root in `CONQUEST_S3_BUCKET` and stay readable with the server's
keys; only new runs get their own buckets. Switching back to `shared` makes
the runs in their own buckets unreadable for the server (it then has only
its own keys), and their claims and buckets stay until deleted.
Run retention (`runRetention`, `CONQUEST_RUN_RETENTION`) is off by default,
so the upgrade to a chart with it deletes nothing; its database migration
(`000010`, column `runs.data_deleted_at` and tables `leases` and
`instance`) runs with the
chart's migration init container as usual. Turning it on deletes, at the
first sweep (within minutes of the rollout), the data of every run that
ended longer ago than the retention period, including runs from before the
upgrade: copy what you want to keep first. Shortening the period later
does the same for the runs it newly covers. With `obc`, the chart's Role
gains `list` on ObjectBucketClaims (for the sweep for claims without a
run); outside the chart, grant it before turning retention on, or that
sweep logs an error each time (the rest works).
Submission attempts of the storage gateway add migration `000011` and need
`conquest.strategy: {type: Recreate}` (or one replica) for the upgrade that
brings them: see *Upgrading to submission attempts* under Storage gateway.
The chart now runs runner and task pods as `<conquest.appname>-pods`
instead of the server's account (the default values set
`CONQUEST_SERVICE_ACCOUNT: conquest` before); Jobs created before keep
their pods' account. Grants the cluster ties to a ServiceAccount don't
move along: if the server's account was granted something for the pods
(e.g. an OpenShift SecurityContextConstraints with `oc adm policy
add-scc-to-user <scc> -z <account>`, or a CNI policy (e.g. Calico,
Cilium) or admission rule keyed on it), grant the same to `<conquest.appname>-pods` before the
upgrade, or new runner and task pods may be refused. If your values set
`conquest.env.CONQUEST_SERVICE_ACCOUNT` to the server's account (as the
old default values did, `conquest`), remove it: the chart refuses to
render with it. Outside the chart, the server refuses to start with it
with `obc` and warns with `shared`.
In every mode, a WES run submission now ends within 25 s of the handler's
start, and a submission whose client disconnected or whose time ran out
before the run was stored stores no run (see obc).
Run files (see Run files) are on after the upgrade to a chart with them:
WES responses then name logs and output files by https URLs on this server
instead of `s3://` URIs. Clients that read the `s3://` URIs (with their own
S3 access) must follow the URLs instead, or set `runFiles.enabled: false`.
During a rolling update (the chart's default strategy), a files URL from a
new pod can briefly reach an old pod without the route and get `404`;
`conquest.strategy: {type: Recreate}` avoids that window.
Also new: finished Nextflow and Snakemake runs list their outputs in
`outputs` (see Run outputs), where they had none. No migration.
The route needs no database migration and no route of its own: it lies
below `/ga4gh/wes/v1/`.
With federation, task logs then name remote tasks by their URL at the
endpoint (`tes_uri`) and carry their state, endpoint and provenance in
`system_logs`; local tasks' `system_logs` gain `state:` and
`endpoint: local` lines too (without federation, task logs stay as they
were). Runs get `outputs/provenance/` for their remote tasks (see Remote
tasks in WES task logs and their provenance; `taskProvenance.enabled:
false` turns the records off). No database migration either.
After the upgrade to a version with storage gateway lifetimes, gateway
capabilities of tasks created more than `storageGateway.maxLifetime`
(default `168h`) ago stop working, running tasks included: raise it
before the upgrade if your tasks queue and run longer. Canceled tasks
lose access at once instead of after the grace period.
After the upgrade to a version that closes storage access with the run,
all tasks of a canceled run lose access as soon as the run is `CANCELING`,
also those of runs canceled before the upgrade. During a rolling upgrade,
replicas of the earlier version still serve such tasks until they are
replaced. No new setting and no database migration.
After the upgrade to a version with task usage, runs also get
`outputs/usage/` for remote tasks whose endpoint records it, with one more
request per ended remote task to every endpoint (`taskUsage.enabled: false`
turns it off).
After the upgrade to a version with record digests, task logs show
`provenance sha256:` and `usage sha256:` after the `provenance:` and
`usage:` lines, for records stored after the upgrade; older records have
none. No database migration (the digests are kept in the tasks' backend
details).
After the upgrade to a version with task output, task logs name a task's
`stdout` and `stderr` only where they were stored (remote tasks that end
after the upgrade); before, `stdout` named a key nothing wrote
(`executor-0.log`). Local tasks and tasks that ended before the upgrade
have neither. `taskLogs.enabled: false` stops storing them.
After the upgrade to a version that says why tasks failed, task logs with
federation (without, they stay as they were) show
`reason:` and `endpoint log:` lines (see Why a task failed) for tasks
that end after the upgrade; remote tasks that ended before show the
endpoint's lines too, as Conquest already stored them. A task that no
backend took now says `endpoint: none` instead of `endpoint: local` and
has no `tes_uri` instead of Conquest's own TES path. No database
migration.
The upgrade to a version where tasks never write their own inputs (see
*What a task may write* under Storage gateway) needs running Nextflow runs
to end first: their tasks were created with the wider `.command.*` upload,
which includes the inputs `.command.sh` and `.command.run`, and with the
storage gateway (remote endpoints or Storage Isolation) such an upload now
gets `403` and fails the task. Use `conquest.strategy: {type: Recreate}`, so
that no old replica creates such tasks meanwhile. Afterwards, tasks that
name one object as input and output are refused with `400`; a `FILE` output no
longer allows writing other objects next to it (`403`); remote tasks with
wildcard outputs that match their inputs, such as Nextflow's `path '.*'`,
fail; and `.command.*` files are uploaded only next to a declared
`.exitcode`. No new setting and no database migration.

CI publishes the images of every push to `master`: to Docker Hub
(`docker.io/anurag1201/*`, `.github/workflows/images.yaml`, this repository
only) and to the GitHub Container Registry of the repository's owner
(`ghcr.io/<owner>/*`, `.github/workflows/ghcr.yaml`, also in forks), tagged
`sha-<short commit>`. The GHCR images (linux/amd64) are scanned with Trivy,
signed with cosign (keyless) and carry build provenance attestations; pin
them by digest (the chart's `tag` values take `sha-<short>@sha256:<digest>`).
A fixable critical or high finding fails the image's scan, and no image
is published unless all scans pass. The scans of the Nextflow runners
don't fail (`scan_fail: "false"` in `ghcr.yaml`): their Nextflow framework
and nf-amazon plugin bundle Java libraries with such findings.
Accepted findings are listed with reasons in `.trivyignore.yaml`.
GHCR has `sha-*` tags only (no `latest` or version tags yet).
The workflow's header shows how to verify them.

### Chart default images

The chart's default images are upstream's Docker Hub images
(`docker.io/anurag1201/*`), all pinned to one upstream commit. They hold
upstream's code only, not this repository's own changes (token
authentication, run owners, storage isolation and run buckets, runner
callback tokens, run retention, CORS, service info, optional Nextflow
plugins): with the default
images, the server ignores those settings, `auth.enabled` included. For
them, set every image to this repository's GHCR images, pinned by digest.

Upgrading from the chart's earlier defaults (`sha-d618619`) to
`sha-3147d10`, which adds the Snakemake task image:

- **Two database migrations**, run by the chart's `migrate` init container
  before the new server starts: `000007_task_routing` adds `tasks.backend_name`
  (default `''`) and `tasks.route`; `000008_task_dispatch` adds
  `tasks.dispatch_attempts` (default `0`), `dispatch_not_before`,
  `dispatch_lease_until` and the partial index `idx_tasks_undispatched`. They
  only add columns and an index, so existing rows need no backfill; the index
  is built without `CONCURRENTLY`, which blocks writes to `tasks` while it
  builds (moments on small tables).
- **Asynchronous task dispatch, on by default** (see Task dispatch): creating
  a TES task now stores it `QUEUED` and answers at once, and a background
  dispatcher submits it. A submission that fails now surfaces as the task's
  `SYSTEM_ERROR` (after up to `CONQUEST_DISPATCH_MAX_ATTEMPTS` retries, about
  15 minutes) instead of an error on the create request.
  `conquest.env.CONQUEST_ASYNC_DISPATCH: "false"` restores submitting before
  answering. Roll this upgrade out with `conquest.strategy: {type:
  Recreate}` (or with no runs active): during a rolling update, a new pod's
  dispatcher can claim a task that an old pod has just stored and is still
  submitting itself, so the task is submitted twice, and an old pod takes a
  task routed to a remote TES endpoint for a Kubernetes Job and fails it.
  Turn on routing to remote endpoints only after the rollout.
- **Other behaviour**: task memory is floored at 128 MiB
  (`CONQUEST_TASK_MIN_RAM_GB`, `0` restores no floor); a task that ends in
  `SYSTEM_ERROR` (e.g. its image can't be pulled) has its Job deleted at
  once, so its pod is no longer there to inspect; tasks whose outputs never
  reach S3 fail; per-task routing to remote TES endpoints and the storage
  gateway come along but stay off until configured.
- **Rolling back** to `sha-d618619`: the old server has no dispatcher and
  leaves every task that is `QUEUED` without a backend there for good, so
  first stop new runs and let the active ones finish, with asynchronous
  dispatch still on (`CONQUEST_ASYNC_DISPATCH: "false"` doesn't help here:
  the server then starts no dispatcher, and tasks already queued stay
  queued), and the old server takes tasks on remote endpoints for
  Kubernetes Jobs and fails them. Check that no task is left active
  (`SELECT count(*) FROM tasks WHERE state NOT IN ('COMPLETE',
  'EXECUTOR_ERROR', 'SYSTEM_ERROR', 'CANCELED', 'PREEMPTED')` gives `0`).
  Then scale the Deployment to 0 replicas, so that no new pod re-applies the
  migrations and no new server reads the dropped columns; run the two down
  migrations with the new server image
  (`migrate -path /migrations -database <DSN> down 2`), since the old image's
  `migrate` init container doesn't know version 8 and fails otherwise; and
  only then roll the chart back to the old tags.

## Design Decisions

- **WES** as the external API, **TES** as the internal execution contract
- **GA4GH v1.1** for both specs (unified state enum)
- **Postgres** as system of record
- **S3/MinIO** as the data plane for inputs, outputs, logs, and metadata
- **UUIDv7** for all IDs — time-sortable, DNS-safe, works as Postgres PKs
  and K8s labels
- Versioned storage layout (`v1/`) so the format can evolve without migration
- **Transparent** object layout in every mode — one object per file, readable
  keys, no chunking. Rules out JuiceFS-style chunk+metadata designs.
- Permissively licensed Go dependencies (Apache 2.0 / MIT / BSD). Two
  non-Go exceptions: the Nextflow runtime bases derive from `amazoncorretto`
  (GPLv2 with Classpath Exception) and the objectfs CSI driver image comes
  from `cr.yandex`

## Tech Debt

Tracked as GitHub issues under the
[`tech-debt`](https://github.com/anuragxxd/conquest/issues?q=is%3Aissue+label%3Atech-debt)
label, triaged `P0` / `P1` / `P2`. Each carries the verified code evidence
for its claim.

Design records that outlived their documents live there too — see
[#33](https://github.com/anuragxxd/conquest/issues/33) for objectfs.

## License

Conquest is licensed under the [Apache License 2.0](LICENSE).
