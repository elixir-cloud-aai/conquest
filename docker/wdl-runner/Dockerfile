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

FROM python:3.12-slim

# apt-get upgrade: the Debian security fixes the python base image doesn't
# have yet. SECURITY_REFRESH (ghcr.yaml passes the build's date and attempt)
# invalidates the build cache from here on, so a build on a new day or a
# re-run doesn't reuse layers with old packages.
ARG SECURITY_REFRESH=
RUN apt-get update \
    && apt-get upgrade -y \
    && apt-get install -y --no-install-recommends bash ca-certificates curl git \
    && rm -rf /var/lib/apt/lists/*

# Install miniwdl and the Conquest TES backend plugin. py-tes declares its
# documentation theme (sphinx_rtd_theme, with Sphinx and docutils) as a
# runtime dependency, which nothing here imports: remove the theme, Sphinx
# and docutils, so that the image doesn't carry docutils CVE-2026-144963
# (the Sphinx releases for Python 3.12 cap docutils below the fixed
# 0.23.1). Sphinx's own small dependencies stay. The import check fails the
# build if the runner needed what was removed. Revisit when py-tes drops
# the theme from its runtime dependencies, or a Sphinx release for Python
# 3.12 allows docutils >= 0.23.1: then remove the uninstall step.
COPY python/miniwdl_conquest_tes /opt/miniwdl_conquest_tes
RUN pip install --no-cache-dir \
    miniwdl==1.12.1 \
    /opt/miniwdl_conquest_tes \
    && pip uninstall -y sphinx-rtd-theme sphinxcontrib-jquery sphinx docutils \
    && python -c "import WDL, tes, miniwdl_conquest_tes"

# --chmod avoids a second 32MB layer duplicating the binary just to set a bit.
COPY --from=go-builder --chmod=755 /conquest /usr/local/bin/conquest

RUN useradd -u 1000 -m conquest \
    && mkdir -p /workspace /tmp \
    && chown -R 1000:1000 /workspace /tmp /home/conquest

USER 1000:1000
WORKDIR /workspace

ENTRYPOINT ["/usr/local/bin/conquest"]
