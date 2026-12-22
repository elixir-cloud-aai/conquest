# Conquest Nextflow runner with an unreleased nf-ga4gh build (temporary).
#
# The regular runner (docker/nf-runner/Dockerfile) on a runtime base
# (docker/nf-runtime/Dockerfile), with nf-ga4gh replaced by a build of pinned
# sources: an upstream commit, upstream pull requests merged in and patches of
# ./patches applied, checked against a git tree and a SHA-256 of the plugin
# zip. Why, and when it goes: README.md here.
#
# The image sets CONQUEST_NEXTFLOW_PLUGIN_PINS, so its runner asks Nextflow
# for exactly this build (internal/engine/nextflow, EnvPluginPins). The build
# is installed where Nextflow looks first and the registry release of
# nf-ga4gh is removed: nothing is fetched from the plugin registry, and the
# prerelease version exists in no registry to fall back to.
#
# A new recipe (another commit, pull request or patch) changes only the
# NF_GA4GH_LOCAL_* arguments below (and adds its patch to ./patches); they
# carry the names of the EOC runbooks' pins.
#
# Build (from the repository root; NXF_BASE_IMAGE is a runtime base of
# docker/nf-runtime for a 25.10.x Nextflow, as for the regular runner):
#   docker build -f docker/nf-ga4gh-eoc/Dockerfile \
#     --build-arg NXF_BASE_IMAGE=<runtime base> .

ARG NXF_BASE_IMAGE=docker.io/anurag1201/conquest-nf-runtime:nf-25.10.4

# ---- Build the plugin ----
# Ubuntu's OpenJDK 21 build: the recipe's SHA-256 pin is reproducible with it
FROM ubuntu:26.04@sha256:a8417def3fc37c2d8cf513fe69ef871d415a45a27847779fae461c5047710edd AS nf-ga4gh-build

ARG JDK_VERSION=21.0.13.1+2-1~26.04.1
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates git python3 \
        "openjdk-21-jdk-headless=${JDK_VERSION}" \
    && rm -rf /var/lib/apt/lists/*

# The recipe (see build-plugin.sh). Source: the pins NF_GA4GH_LOCAL_* of
# uniqueg/project-context, elixir-on-cloud/runbooks/pins.env (2026-12-21):
# upstream main e872915 (1.6.0 plus #38), merged with nextflow-io/nf-ga4gh#42
# (output globs, head c6f0910), plus patch 0001 (outputs that may be missing
# declared as wildcards)
ARG NF_GA4GH_LOCAL_VERSION=1.6.1-eoc.1
ARG NF_GA4GH_LOCAL_GIT=https://github.com/nextflow-io/nf-ga4gh
ARG NF_GA4GH_LOCAL_BASE=e872915f181a9788393d821402c94765e10f5392
ARG NF_GA4GH_LOCAL_MERGES=https://github.com/nextflow-io/nf-ga4gh,c6f091056adf2bc29cd2763ac40514bfbac2b419
ARG NF_GA4GH_LOCAL_UNION=src/test/groovy/nextflow/ga4gh/tes/executor/TesTaskHandlerTest.groovy
ARG NF_GA4GH_LOCAL_PATCHES=0001-optional-outputs-as-wildcards.patch
ARG NF_GA4GH_LOCAL_TREE=7d2149cf4c5b1a56e2123b4ab4f35847e8e7f15e
ARG NF_GA4GH_LOCAL_ZIP_SHA256=649149bbec5cd4d9c5d211bac3eb0c8fecfe054fffd3760389cee5c9afe6c50e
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

ARG NF_GA4GH_LOCAL_VERSION=1.6.1-eoc.1

USER root

# The registry release out, the build in
RUN rm -rf /.nextflow/plugins/nf-ga4gh-*
COPY --from=nf-ga4gh-build --chown=1000:1000 \
    /out/nf-ga4gh-${NF_GA4GH_LOCAL_VERSION} /.nextflow/plugins/nf-ga4gh-${NF_GA4GH_LOCAL_VERSION}

COPY --from=go-builder --chmod=755 /conquest /usr/local/bin/conquest

ENV CONQUEST_NEXTFLOW_PLUGIN_PINS="nf-ga4gh@${NF_GA4GH_LOCAL_VERSION}"

ARG NXF_PLUGINS_ALLOWED="nf-ga4gh,nf-amazon,nf-schema,nf-validation,nf-core-utils,nf-fgbio,nf-prov"
ENV NXF_PLUGINS_ALLOWED=${NXF_PLUGINS_ALLOWED}
ENV NXF_ANSI_LOG=false

LABEL nextflow.plugin.nf-ga4gh="${NF_GA4GH_LOCAL_VERSION}"

USER 1000:1000
WORKDIR /workspace

ENTRYPOINT ["/usr/local/bin/conquest"]
