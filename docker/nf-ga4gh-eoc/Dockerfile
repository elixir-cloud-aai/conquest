# Conquest Nextflow runner with an unreleased nf-ga4gh build (temporary).
#
# The regular runner (docker/nf-runner/Dockerfile) on a runtime base
# (docker/nf-runtime/Dockerfile), with nf-ga4gh replaced by a build of pinned
# sources: an upstream commit, upstream pull requests merged in and patches of
# ./patches applied, checked against a git tree and a SHA-256 of the plugin
# zip. Why, and when it goes: README.md here.
#
# The image sets CONQUEST_NEXTFLOW_PLUGIN_PINS, so its runner asks Nextflow
# for exactly this build (internal/engine/nextflow, EnvPluginPins). The
# plugins live in /opt/nextflow/plugins (NXF_PLUGINS_DIR), not under
# /.nextflow: runner pods mount an empty volume there (Conquest's runner Job,
# internal/backend/k8s/run_jobspec.go). The registry release of nf-ga4gh is
# left out: the prerelease version exists in no registry to fall back to.
#
# A new recipe (another commit, pull request or patch) changes only the
# NF_GA4GH_LOCAL_* arguments below (and adds its patch to ./patches).
#
# Build (from the repository root; NXF_BASE_IMAGE is a runtime base of
# docker/nf-runtime for a 25.10.x Nextflow, as for the regular runner):
#   docker build -f docker/nf-ga4gh-eoc/Dockerfile \
#     --build-arg NXF_BASE_IMAGE=<runtime base> .

ARG NXF_BASE_IMAGE=docker.io/anurag1201/conquest-nf-runtime:nf-25.10.4
# The plugin's version and the SHA-256 of its zip, used by two stages: set
# here only (part of the recipe below)
ARG NF_GA4GH_LOCAL_VERSION=1.6.1-eoc.3
ARG NF_GA4GH_LOCAL_ZIP_SHA256=c1ea76c4f8a414b48c00d93d8097eb6420b8ed34321c7094041e54faff3c1cc2
# nf-co2footprint, an optional plugin (internal/engine/nextflow,
# OptionalPlugins): the version that Conquest pins for Nextflow 25.10.4 and
# the SHA-512 of its zip in the Nextflow plugin registry; both change
# together with that pin. Source: sha512sum of the registry's zip,
# 2026-12-24.
ARG NF_CO2FOOTPRINT_VERSION=1.2.1
ARG NF_CO2FOOTPRINT_ZIP_SHA512=1a7fda6a2c70d553b0cd05f43fe954cf814ec6e00d773a3845301ee6e34760ee8553538884a1e4e4928def42aaa2d4956ddeb1432b3065958e97d9f25708ccae

# ---- Build the plugin ----
# Ubuntu's OpenJDK 21 build: the recipe's SHA-256 pin is reproducible with it
FROM ubuntu:26.04@sha256:a8417def3fc37c2d8cf513fe69ef871d415a45a27847779fae461c5047710edd AS nf-ga4gh-build

ARG JDK_VERSION=21.0.13.1+2-1~26.04.1
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates git python3 \
        "openjdk-21-jdk-headless=${JDK_VERSION}" \
    && rm -rf /var/lib/apt/lists/*

# The recipe (see build-plugin.sh): upstream main e872915 (1.6.0 plus
# nextflow-io/nf-ga4gh#38), merged with nextflow-io/nf-ga4gh#42 (output
# globs, head c6f0910; released in 1.6.1 since), plus patch 0001 (outputs
# that may be missing declared as wildcards), patch 0002 (outputs in
# subdirectories of the task rooted at the work dir) and patch 0003
# (outputs without a type declared as wildcards matching only their name,
# so that directories upload as directories); all three in no release
# yet. The values are the source of truth; deployments that build the same
# recipe locally compare theirs with these.
ARG NF_GA4GH_LOCAL_VERSION
ARG NF_GA4GH_LOCAL_GIT=https://github.com/nextflow-io/nf-ga4gh
ARG NF_GA4GH_LOCAL_BASE=e872915f181a9788393d821402c94765e10f5392
ARG NF_GA4GH_LOCAL_MERGES=https://github.com/nextflow-io/nf-ga4gh,c6f091056adf2bc29cd2763ac40514bfbac2b419
ARG NF_GA4GH_LOCAL_UNION=src/test/groovy/nextflow/ga4gh/tes/executor/TesTaskHandlerTest.groovy
ARG NF_GA4GH_LOCAL_PATCHES="0001-optional-outputs-as-wildcards.patch 0002-outputs-in-subdirectories.patch 0003-untyped-outputs-as-exact-wildcards.patch"
ARG NF_GA4GH_LOCAL_TREE=5e2958faacdbe88060774a40186560ede766233d
ARG NF_GA4GH_LOCAL_ZIP_SHA256
ARG NF_GA4GH_LOCAL_TESTS=true

COPY docker/nf-ga4gh-eoc/build-plugin.sh /build/build-plugin.sh
COPY docker/nf-ga4gh-eoc/patches/ /build/patches/
RUN bash /build/build-plugin.sh /build/patches /out

# ---- Build conquest binary (as docker/nf-runner/Dockerfile) ----
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS go-builder

ARG TARGETOS=linux
ARG TARGETARCH=amd64

RUN apk add --no-cache ca-certificates tzdata

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -ldflags="-s -w" -o /conquest ./cmd/conquest/

# ---- Runner ----
FROM ${NXF_BASE_IMAGE}

ARG NF_GA4GH_LOCAL_VERSION
ARG NF_GA4GH_LOCAL_ZIP_SHA256
ARG NF_CO2FOOTPRINT_VERSION
ARG NF_CO2FOOTPRINT_ZIP_SHA512

USER root

# The plugins outside /.nextflow (see above): the base's, without its
# nf-ga4gh, and the build, checked again here with the base's own tools
# (Gradle ran downloaded code in the build stage) and unpacked as `nextflow
# plugin install` does. Owned by the runner's user and group 0, writable
# for both, so plugins a workflow declares can still be installed there.
ENV NXF_PLUGINS_DIR=/opt/nextflow/plugins
COPY --from=nf-ga4gh-build /out/nf-ga4gh-${NF_GA4GH_LOCAL_VERSION}.zip /tmp/nf-ga4gh.zip
RUN set -eux; \
    echo "${NF_GA4GH_LOCAL_ZIP_SHA256}  /tmp/nf-ga4gh.zip" | sha256sum -c -; \
    mkdir -p "${NXF_PLUGINS_DIR}"; \
    for d in /.nextflow/plugins/*/; do \
        case "$(basename "$d")" in nf-ga4gh-*) ;; *) cp -a "$d" "${NXF_PLUGINS_DIR}/" ;; esac; \
    done; \
    dir="${NXF_PLUGINS_DIR}/nf-ga4gh-${NF_GA4GH_LOCAL_VERSION}"; \
    python3 -I -m zipfile -e /tmp/nf-ga4gh.zip "$dir"; \
    tr -d '\r' < "$dir/classes/META-INF/MANIFEST.MF" | grep -qx "Plugin-Version: ${NF_GA4GH_LOCAL_VERSION}"; \
    rm -rf /tmp/nf-ga4gh.zip /.nextflow/plugins; \
    chown -R 1000:0 /opt/nextflow; \
    chmod -R g=u /opt/nextflow

# nf-co2footprint, unpacked next to the other plugins, checked against its
# SHA-512 and its manifest. Nextflow loads it only where Conquest allows it
# (CONQUEST_NEXTFLOW_CO2FOOTPRINT) and a workflow declares this version.
# Its builds target Java 21: the runtime base must run 21 or later.
RUN set -eux; \
    java -version 2>&1 | head -n1 | grep -Eq 'version "(2[1-9]|[3-9][0-9])'; \
    curl -fsSL -o /tmp/nf-co2footprint.zip \
        "https://registry.nextflow.io/api/v1/plugins/nf-co2footprint/${NF_CO2FOOTPRINT_VERSION}/download/nf-co2footprint-${NF_CO2FOOTPRINT_VERSION}.zip"; \
    echo "${NF_CO2FOOTPRINT_ZIP_SHA512}  /tmp/nf-co2footprint.zip" | sha512sum -c -; \
    dir="${NXF_PLUGINS_DIR}/nf-co2footprint-${NF_CO2FOOTPRINT_VERSION}"; \
    python3 -I -m zipfile -e /tmp/nf-co2footprint.zip "$dir"; \
    manifest="$dir/classes/META-INF/MANIFEST.MF"; \
    test -r "$manifest" || manifest="$dir/META-INF/MANIFEST.MF"; \
    tr -d '\r' < "$manifest" | grep -qx "Plugin-Version: ${NF_CO2FOOTPRINT_VERSION}"; \
    rm -f /tmp/nf-co2footprint.zip; \
    chown -R 1000:0 "$dir"; \
    chmod -R g=u "$dir"

COPY --from=go-builder --chmod=755 /conquest /usr/local/bin/conquest

ENV CONQUEST_NEXTFLOW_PLUGIN_PINS="nf-ga4gh@${NF_GA4GH_LOCAL_VERSION}"

ARG NXF_PLUGINS_ALLOWED="nf-ga4gh,nf-amazon,nf-schema,nf-validation,nf-core-utils,nf-fgbio,nf-prov"
ENV NXF_PLUGINS_ALLOWED=${NXF_PLUGINS_ALLOWED}
ENV NXF_ANSI_LOG=false

LABEL nextflow.plugin.nf-ga4gh="${NF_GA4GH_LOCAL_VERSION}" \
      nextflow.plugin.nf-co2footprint="${NF_CO2FOOTPRINT_VERSION}"

USER 1000:1000
WORKDIR /workspace

ENTRYPOINT ["/usr/local/bin/conquest"]
