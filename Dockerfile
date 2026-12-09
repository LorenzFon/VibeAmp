# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/vibe-mcp ./cmd/vibe-mcp

FROM python:3.14-slim

ARG MISTRAL_VIBE_VERSION=

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates git \
    && rm -rf /var/lib/apt/lists/* \
    && git config --system --add safe.directory '*'

# uv installs the Vibe CLI; the binary lands in /usr/local/bin so every user
# can run it.
COPY --from=ghcr.io/astral-sh/uv:0.12.9 /uv /uvx /usr/local/bin/
ENV UV_TOOL_BIN_DIR=/usr/local/bin \
    UV_TOOL_DIR=/opt/uv-tools \
    UV_LINK_MODE=copy
RUN uv tool install --python 3.14 "mistral-vibe${MISTRAL_VIBE_VERSION:+==$MISTRAL_VIBE_VERSION}" \
    && rm -rf /root/.cache/uv

COPY --from=build /out/vibe-mcp /usr/local/bin/vibe-mcp

RUN useradd --create-home --uid 1000 vibe \
    && mkdir -p /workspace /data/vibe \
    && chown vibe:vibe /workspace /data/vibe

ENV HOME=/home/vibe \
    VIBE_HOME=/data/vibe \
    VIBE_WORKSPACE=/workspace

USER vibe
WORKDIR /workspace

ENTRYPOINT ["vibe-mcp"]
