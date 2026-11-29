# Snakemake 7.x runner image.
#
# SM7 workflows run all tasks locally inside the runner pod (no TES executor).
# This image bundles Snakemake 7.32.4, Miniforge (conda), and the Conquest
# runner binary. The runner uses --cores N --use-conda --keep-going mode.
#
# Build:
#   docker build -f docker/smk-runner/v7.Dockerfile \
#     --platform linux/amd64 \
#     -t registry.example.com/conquest/conquest-smk-7.32.4-runner:release-20260329 .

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

FROM python:3.11-slim

# Pin to SM7 — the last release before the v8 breaking changes.
ARG SNAKEMAKE_VERSION=7.32.4
# Pinned for reproducible builds; see Dockerfile for why releases/latest broke.
ARG MINIFORGE_VERSION=26.3.2-3

# apt-get upgrade: the Debian security fixes the python base image doesn't
# have yet. SECURITY_REFRESH (ghcr.yaml passes the build's date and attempt)
# invalidates the build cache from here on, so a build on a new day or a
# re-run doesn't reuse layers with old packages.
ARG SECURITY_REFRESH=
RUN apt-get update \
    && apt-get upgrade -y \
    && apt-get install -y --no-install-recommends \
       bash bzip2 ca-certificates curl git procps build-essential \
    && rm -rf /var/lib/apt/lists/*

# Install Miniforge (conda) — needed for --use-conda.
# Miniforge ships per-architecture installers, so resolve the asset from the
# actual build platform instead of hardcoding x86_64 -- that made arm64 builds
# download the amd64 installer and fail.
# Packages with fixed vulnerabilities in the pinned Miniforge's base
# environment are raised to their fixed versions, as in Dockerfile (keep
# the floors in step).
RUN set -eux; \
    case "$(uname -m)" in \
        x86_64)  MINIFORGE_ARCH=x86_64 ;; \
        aarch64|arm64) MINIFORGE_ARCH=aarch64 ;; \
        *) echo "unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://github.com/conda-forge/miniforge/releases/download/${MINIFORGE_VERSION}/Miniforge3-${MINIFORGE_VERSION}-Linux-${MINIFORGE_ARCH}.sh" -o /tmp/miniforge.sh; \
    bash /tmp/miniforge.sh -b -p /opt/conda; \
    rm /tmp/miniforge.sh; \
    py="$(/opt/conda/bin/python -c 'import sys; print("%d.%d" % sys.version_info[:2])')"; \
    CONDA_AUTO_UPDATE_CONDA=false /opt/conda/bin/conda install -y -n base \
        --override-channels -c conda-forge \
        "python=${py}" "brotli-python>=1.2.1" "certifi>=2026.10.18" \
        "msgpack-python>=1.2.3" "urllib3>=2.8.0"; \
    /opt/conda/bin/conda clean -py

ENV PATH=/opt/conda/bin:$PATH

# Install the SM7 Python stack with the system Python 3.11 runtime.
# pandas<2 does not have wheels for newer Python versions pulled in by Miniforge.
# setuptools: 80.10.2 vendors fixed jaraco.context and wheel; <81 keeps
# pkg_resources, which snakemake.utils.min_version() of SM7 imports.
RUN /usr/local/bin/python -m pip install --no-cache-dir --upgrade pip \
       "setuptools>=80.10.2,<81" \
    && /usr/local/bin/python -m pip install --no-cache-dir \
       "snakemake==${SNAKEMAKE_VERSION}" \
       "numpy<2" \
       "pandas>=1.5,<2" \
       "pulp>=2.7,<2.8"

# setuptools 80.9+ turns the pkg_resources deprecation warning, which
# min_version() of SM7 triggers, from a hidden DeprecationWarning into a
# UserWarning: keep it hidden, as with the base image's setuptools.
ENV PYTHONWARNINGS="ignore:pkg_resources is deprecated as an API:UserWarning"

# No executor plugin for SM7 — tasks run locally via --cores N.

# OpenShift runs a container as an arbitrary UID from the namespace's range
# with GID 0 (root group), whatever USER says. Give group 0 the owner's
# permissions on everything the image writes to (the group-0 pattern), so
# that UID works as well as 1000: /workspace, /opt/conda (conda envs and
# package cache), and the home directory (HOME is set because such a UID
# has no passwd entry; Snakemake and conda keep caches there). /tmp stays
# world-writable with the sticky bit.
RUN useradd -u 1000 -m conquest \
    && mkdir -p /workspace /tmp \
    && chown -R 1000:0 /workspace /opt/conda /home/conquest \
    && chmod -R g=u /workspace /opt/conda /home/conquest \
    && chmod 1777 /tmp

ENV HOME=/home/conquest

# --chmod avoids a second 32MB layer duplicating the binary just to set a bit.
COPY --from=go-builder --chmod=755 /conquest /usr/local/bin/conquest

USER 1000:1000
WORKDIR /workspace

ENTRYPOINT ["/usr/local/bin/conquest"]
