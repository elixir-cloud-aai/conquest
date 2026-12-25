# Nextflow runner with an unreleased nf-ga4gh build (temporary)

The image `conquest-nf-25.10.4-nf-ga4gh-eoc-runner`: the Nextflow 25.10.4
runner with an nf-ga4gh plugin built from pinned sources instead of the
registry release 1.4.0. It exists until an nf-ga4gh release has the changes
it needs, then goes again.

## Why

Nextflow runs through Conquest fail at tasks with outputs that may be
missing (optional outputs, brace alternatives such as the nf-core hifiasm
module's `primary_contigs`): nf-ga4gh declares them as plain TES output
files, and TES servers fail the task when one is missing. The fix,
[`patches/0001-optional-outputs-as-wildcards.patch`](patches/0001-optional-outputs-as-wildcards.patch),
is in no nf-ga4gh release yet.

They also fail at tasks with outputs in a subdirectory that the task
creates itself (such as `fastq_chunks/*.fastq.gz` of epi2me-labs/wf-alignment):
TES servers create the output's directory before the task runs (Funnel
its parent directory; TESK, going by its filer's code, the deepest
directory without wildcards), and
the task's own `mkdir` then fails. The fix,
[`patches/0002-outputs-in-subdirectories.patch`](patches/0002-outputs-in-subdirectories.patch),
roots such outputs at the work dir (`fastq_chunk[s]/*.fastq.gz`); it is in
no nf-ga4gh release either. Plain file names in subdirectories become
wildcards ending in `*` (`result[s]/out.txt*`), as optional outputs do,
and so do directory outputs in subdirectories (`ou[t]/sub*`, still of
type `DIRECTORY`):
the TES server no longer fails the task when such a file is missing
(Nextflow's own output check still does), and the wildcard also matches
files whose names start the same. The fix is verified on Funnel only; TESK
and Poiesis come with the first runs through a deployment.

And they fail at tasks with a directory output that has no
`type: 'dir'`, which is normal Nextflow style (`path 'index'`, nf-core's
`untar` and Bismark index modules): Nextflow can't tell before the task
runs whether such an output is a file or a directory, and nf-ga4gh
declares it as `FILE` with the URL of one object
([nextflow-io/nf-ga4gh#11](https://github.com/nextflow-io/nf-ga4gh/issues/11),
point 1). TESK's filer then fails on the directory, and Poiesis uploads
its files one by one below the output URL, which Conquest's storage
gateway refuses with `403`, because a `FILE` output's capability covers
exactly one object. The fix,
[`patches/0003-untyped-outputs-as-exact-wildcards.patch`](patches/0003-untyped-outputs-as-exact-wildcards.patch),
declares an output without `type: 'file'` or `type: 'dir'` as a wildcard
that matches only its name (`index` becomes `inde[*x]`, with the work dir
as URL and `path_prefix`): TES servers upload each match of a wildcard as
a file or a directory, whichever it is, and Conquest's storage gateway
recognises such exact wildcards and gives each a grant for its name only,
as a file or a directory (Conquest README, "Storage gateway"). Outputs
typed `file` or `dir` keep their plain path. Trade-offs: the TES server
no longer fails the task when such an output is missing (Nextflow's own output check still
does); an empty directory isn't uploaded (object stores have no empty
directories), so Nextflow reports it missing, as before; a name whose last
path component has no ASCII letter, digit or underscore (such as `--`) gets
a trailing `*` instead and can match more names, and, like every pattern the
gateway doesn't recognise as exact (a name with a backslash, or with a
literal brace group as below), gets a write grant for any key below the
task's work dir, not only its name; a name with a literal
brace group that Nextflow doesn't glob (`path '{x,y}.txt', glob: false`)
is now split into alternatives by Conquest's brace expansion of wildcard
outputs and fails as missing; and Poiesis' operator option
`taskpods.outputGlobFallback` must stay off (its default): with it on, a
missing untyped output makes Poiesis upload the whole work dir, which the
gateway refuses (`403`), and the task fails. Verified on Funnel; TESK and
Poiesis come with the next runs through a deployment.

The build also has
[nextflow-io/nf-ga4gh#42](https://github.com/nextflow-io/nf-ga4gh/pull/42)
(output globs), which nf-ga4gh 1.6.1 has released since. It was made for
[elixir-cloud-aai/generic-issues#265](https://github.com/elixir-cloud-aai/generic-issues/issues/265);
patches 0002 and 0003 come from the workflow tests of
[elixir-cloud-aai/generic-issues#264](https://github.com/elixir-cloud-aai/generic-issues/issues/264).

## What is in it

- [`Dockerfile`](Dockerfile): builds the plugin from the recipe in its
  `NF_GA4GH_LOCAL_*` arguments, then the regular runner (as
  `docker/nf-runner/Dockerfile`) on a runtime base of `docker/nf-runtime`,
  with the registry's nf-ga4gh left out and the plugins in
  `/opt/nextflow/plugins` (`NXF_PLUGINS_DIR`), outside `/.nextflow`, where
  Conquest's runner pods mount an empty volume. The runner stage checks
  the zip's SHA-256 again with the base's own tools before it unpacks it. It sets
  `CONQUEST_NEXTFLOW_PLUGIN_PINS=nf-ga4gh@<version>`, so its runner asks
  Nextflow for exactly that build (Conquest README, "Supported Engines").
- [`build-plugin.sh`](build-plugin.sh): the recipe: an upstream commit,
  upstream commits merged in, patches of [`patches/`](patches/) applied; the
  sources must have the pinned git tree, the plugin's tests must pass and
  the plugin zip must have the pinned SHA-256 (reproducible with Ubuntu's
  OpenJDK 21 package pinned in the Dockerfile). The version is a prerelease
  (`1.6.1-eoc.3`), which no plugin registry has, so Nextflow can't fetch
  another build under that name.
- [`check-plugins.sh`](check-plugins.sh): checks in the image that Nextflow
  starts exactly the installed plugins and fetches none. The `ghcr` workflow
  runs it on every pull request, offline and as in a runner pod (empty
  `/.nextflow` and `/tmp`), and requires every plugin of the matrix
  entry's `plugin_expect` to start. Optional plugins, which the image
  carries outside its `NXF_PLUGINS_ALLOWED`, are named in `plugin_optional`
  (`CHECK_OPTIONAL_PLUGINS`): the check allows them, as the runner does
  where a deployment allows them.
- [`check-co2footprint.sh`](check-co2footprint.sh): checks in the image,
  offline, with Conquest's preset config
  ([`co2footprint.config`](co2footprint.config), which a Go test keeps
  equal to what Conquest renders), that a run with a preset starts the
  pinned nf-co2footprint, whether the workflow's config declares another
  version or none, and writes its files under `/workspace/co2footprint`;
  and that a run without a preset doesn't load it. The `ghcr` workflow
  runs it for matrix entries with `co2footprint_check`.

## Using it

The `ghcr` workflow publishes it with the other images
(`ghcr.io/<owner>/conquest-nf-25.10.4-nf-ga4gh-eoc-runner:sha-<commit>`).
A deployment picks it for Nextflow 25.10.4 only, in the chart values:

```yaml
conquest:
  nextflowRunnerImages:
    "25.10.4": ghcr.io/<owner>/conquest-nf-25.10.4-nf-ga4gh-eoc-runner:sha-<commit>@sha256:<digest>
```

Runs that ask for another Nextflow version keep the regular images.

The image also carries the optional plugin nf-co2footprint (the version of
`NF_CO2FOOTPRINT_VERSION`, 1.2.1, checked against
`NF_CO2FOOTPRINT_ZIP_SHA512` and its manifest), in `/opt/nextflow/plugins`
next to the others. Only runs with one of the deployment's presets load
it (chart `nextflow.co2footprint`; the main README, "nf-co2footprint
presets"). Its version changes together with Conquest's pin in
`internal/engine/nextflow/runtime.go` and `plugin_expect` in the `ghcr`
workflow.

Plugins a workflow declares itself (for example nf-schema) are installed
into `/opt/nextflow/plugins` at run time. That directory is writable for
UID 1000 and for group 0: with pods running as another user
and a group other than 0 (`CONQUEST_POD_RUN_AS_USER`,
`CONQUEST_POD_RUN_AS_GROUP`), such workflows fail; the platform plugins
still load.

## Changing the recipe

Another upstream commit, pull request head or patch: put a new patch into
`patches/`, change the `NF_GA4GH_LOCAL_*` arguments in the Dockerfile
(a new prerelease version, the new tree and SHA-256; take them from a local
build of the same recipe) and the version in the image's
`CONQUEST_NEXTFLOW_PLUGIN_PINS` follows. Move the matrix entry's
`plugin_expect` in `.github/workflows/ghcr.yaml` to the new version too:
the plugin check fails when that build doesn't start. The SHA-256 holds
for the OpenJDK package pinned in the Dockerfile (`JDK_VERSION`): once
Ubuntu drops that version, the build stops, and the JDK pin and the
SHA-256 move together.

## Removal

The image goes once an nf-ga4gh release has nextflow-io/nf-ga4gh#42 and
the behaviour of all three patches: 0001 (optional outputs), 0002 (outputs
in subdirectories) and 0003 (outputs without a type). A release with only
some of them is not enough: without 0002, tasks such as wf-alignment's
`fastcat` fail again; without 0003, every task with an untyped directory
output does.
[elixir-cloud-aai/generic-issues#263](https://github.com/elixir-cloud-aai/generic-issues/issues/263)
tracks the release with nf-ga4gh#42, and the removal note of
[elixir-cloud-aai/generic-issues#265](https://github.com/elixir-cloud-aai/generic-issues/issues/265)
names patch 0001 only. Patch 0003's upstream issue is nextflow-io/nf-ga4gh#11
(point 1); patches 0001 and 0002 have none yet, so check all three changes
in the release notes. Then the regular runner images move to that release
and deployments drop this image from `nextflowRunnerImages`.
Then delete this folder and its entry in `.github/workflows/ghcr.yaml`.
