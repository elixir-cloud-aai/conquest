# Nextflow runner with an unreleased nf-ga4gh build (temporary)

The image `conquest-nf-25.10.4-nf-ga4gh-eoc-runner`: the Nextflow 25.10.4
runner with an nf-ga4gh plugin built from pinned sources instead of the
registry release 1.4.0. It exists until an nf-ga4gh release has the changes
it needs, then goes again.

## Why

Nextflow runs through Conquest fail at tasks with outputs that may be
missing (optional outputs, brace alternatives such as the nf-core hifiasm
module's `primary_contigs`) and at output globs, until nf-ga4gh has
[nextflow-io/nf-ga4gh#42](https://github.com/nextflow-io/nf-ga4gh/pull/42)
(output globs) and the fix in
[`patches/0001-optional-outputs-as-wildcards.patch`](patches/0001-optional-outputs-as-wildcards.patch)
(outputs that may be missing, declared as wildcards; not upstream yet).
This image runs workflows that need both now. It was made for
[elixir-cloud-aai/generic-issues#265](https://github.com/elixir-cloud-aai/generic-issues/issues/265).

## What is in it

- [`Dockerfile`](Dockerfile): builds the plugin from the recipe in its
  `NF_GA4GH_LOCAL_*` arguments, then the regular runner (as
  `docker/nf-runner/Dockerfile`) on a runtime base of `docker/nf-runtime`,
  with the registry's nf-ga4gh removed and the build installed in
  `$NXF_HOME/plugins/nf-ga4gh-<version>/`. It sets
  `CONQUEST_NEXTFLOW_PLUGIN_PINS=nf-ga4gh@<version>`, so its runner asks
  Nextflow for exactly that build (Conquest README, "Supported Engines").
- [`build-plugin.sh`](build-plugin.sh): the recipe: an upstream commit,
  upstream commits merged in, patches of [`patches/`](patches/) applied; the
  sources must have the pinned git tree, the plugin's tests must pass and
  the plugin zip must have the pinned SHA-256 (reproducible with Ubuntu's
  OpenJDK 21 package pinned in the Dockerfile). The version is a prerelease
  (`1.6.1-eoc.1`), which no plugin registry has, so Nextflow can't fetch
  another build under that name.
- [`check-plugins.sh`](check-plugins.sh): checks in the image that Nextflow
  starts exactly the installed plugins and fetches none. The `ghcr` workflow
  runs it offline on every pull request.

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

## Changing the recipe

Another upstream commit, pull request head or patch: put a new patch into
`patches/`, change the `NF_GA4GH_LOCAL_*` arguments in the Dockerfile
(a new prerelease version, the new tree and SHA-256; take them from a local
build of the same recipe) and the version in the image's
`CONQUEST_NEXTFLOW_PLUGIN_PINS` follows. The arguments carry the names of
the pins of the EOC runbooks' local build, so both can be compared line by
line.

## Removal

Once an nf-ga4gh release has both changes
([elixir-cloud-aai/generic-issues#263](https://github.com/elixir-cloud-aai/generic-issues/issues/263)),
the regular runner images move to that release and deployments drop this
image from `nextflowRunnerImages`. Then delete this folder and its entry in
`.github/workflows/ghcr.yaml`.
