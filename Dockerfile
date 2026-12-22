# Every outside image comes from the factory's store by the digest
# upstream-images.txt pins (roadmap 203). A build with no login to the
# store (a local one) passes UPSTREAM= and pulls the same digests from
# their upstreams.
ARG UPSTREAM=git.aisoftwarefactory.world/upstream/
FROM ${UPSTREAM}docker.io/library/golang:1.26.12@sha256:f428f2b6fd3eba673d716c52be465c3881127a51c1b4ebe3d6e21dc19a27530d AS build
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# roadmap 232: this stage's only clock is the commit's; ci.yml passes
# --build-arg SOURCE_DATE_EPOCH=<commit time> so a content-identical tree
# builds the same digest at any wall-clock time. The stage builds offline
# (roadmap 203, step 2): its module cache is the store's go-modules
# tarball of this go.sum, restored below in the GOPROXY file layout
# scripts/upstream-files uploads; GOPROXY=off leaves no fallback, so a
# missing or wrong store copy fails the build and go.sum stays the
# content pin, and GOFLAGS=-mod=mod keeps the download a read of the
# cache, not a rewrite of go.mod.
ARG SOURCE_DATE_EPOCH
ENV SOURCE_DATE_EPOCH=$SOURCE_DATE_EPOCH \
    GOPROXY=off \
    GOFLAGS=-mod=mod
WORKDIR /src
COPY go.mod go.sum ./
# Go telemetry off before the first go call: its counter files carry the
# build's date, and `go telemetry off` would date its mode file too; an
# undated "off" is the same mode.
RUN mkdir -p "$HOME/.config/go/telemetry" && printf off > "$HOME/.config/go/telemetry/mode" \
      && sum=$(sha256sum go.sum | awk '{print $1}') \
      && i=0 && until wget -nv -t 1 -T 60 -O /tmp/go-modules.tar.gz "https://git.aisoftwarefactory.world/api/packages/upstream/generic/go-modules/$sum/go-modules.tar.gz"; do \
           i=$((i+1)); [ "$i" -lt 5 ] || { echo "go-modules: the store did not answer in five tries" >&2; exit 1; }; \
           echo "go-modules: retry $i after a failed fetch"; sleep $((i * 10)); \
         done \
      && mkdir -p "$(go env GOMODCACHE)/cache/download" \
      && tar -C "$(go env GOMODCACHE)/cache/download" -xzf /tmp/go-modules.tar.gz \
      && rm /tmp/go-modules.tar.gz \
      && go mod download
COPY cmd/ cmd/
COPY internal/ internal/
# the root package (pins.go) compiles the lists in
COPY pins.go upstream-files.txt upstream-images.txt ./
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/factory-gateway ./cmd/factory-gateway \
 && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/factoryd ./cmd/factoryd

# codemap links tree-sitter's C: it builds with cgo on the Debian golang
# image, whose gcc and glibc link it static, so it runs in any image the
# harness copies it into. osusergo keeps archive/tar's os/user off glibc's
# NSS. Offline on the store's go-modules tarball, as the build stage.
FROM ${UPSTREAM}docker.io/library/golang:1.26.12@sha256:f428f2b6fd3eba673d716c52be465c3881127a51c1b4ebe3d6e21dc19a27530d AS codemap
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
ARG SOURCE_DATE_EPOCH
ENV SOURCE_DATE_EPOCH=$SOURCE_DATE_EPOCH \
    GOPROXY=off \
    GOFLAGS=-mod=mod
WORKDIR /src
COPY go.mod go.sum ./
RUN mkdir -p "$HOME/.config/go/telemetry" && printf off > "$HOME/.config/go/telemetry/mode" \
      && sum=$(sha256sum go.sum | awk '{print $1}') \
      && i=0 && until wget -nv -t 1 -T 60 -O /tmp/go-modules.tar.gz "https://git.aisoftwarefactory.world/api/packages/upstream/generic/go-modules/$sum/go-modules.tar.gz"; do \
           i=$((i+1)); [ "$i" -lt 5 ] || { echo "go-modules: the store did not answer in five tries" >&2; exit 1; }; \
           echo "go-modules: retry $i after a failed fetch"; sleep $((i * 10)); \
         done \
      && mkdir -p "$(go env GOMODCACHE)/cache/download" \
      && tar -C "$(go env GOMODCACHE)/cache/download" -xzf /tmp/go-modules.tar.gz \
      && rm /tmp/go-modules.tar.gz \
      && go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY pins.go upstream-files.txt upstream-images.txt ./
RUN CGO_ENABLED=1 go build -tags osusergo -trimpath -buildvcs=false -ldflags='-s -w -extldflags "-static"' -o /out/codemap ./cmd/codemap

FROM ${UPSTREAM}docker.io/library/debian:bookworm-slim@sha256:311f7a192fd9a92b165a86b32fa3aae9005b11849bfb1db2d4fd784559ee464f
LABEL org.opencontainers.image.source=https://git.aisoftwarefactory.world/sf/ai-software-factory-code
ARG DEBIAN_SNAPSHOT=20261122T000000Z
# git: factoryd's GitHub exports of mode pull_requests fetch and push with
# it; ca-certificates: every HTTPS call of both binaries; util-linux: prlimit,
# factoryd's address-space cap on the git that reads a sandbox's pack. Debian's packages
# come from snapshot.debian.org at DEBIAN_SNAPSHOT, as in Dockerfile.runner,
# which says why; the install's clocks go with it.
RUN printf '%s\n' 'Acquire::Retries "8";' 'Acquire::http::Timeout "60";' 'Acquire::https::Timeout "60";' 'Acquire::Check-Valid-Until "false";' \
           > /etc/apt/apt.conf.d/80snapshot \
      && rm /etc/apt/sources.list.d/debian.sources \
      && printf '%s\n' "deb http://snapshot.debian.org/archive/debian/${DEBIAN_SNAPSHOT} bookworm main" \
           "deb http://snapshot.debian.org/archive/debian/${DEBIAN_SNAPSHOT} bookworm-updates main" \
           "deb http://snapshot.debian.org/archive/debian-security/${DEBIAN_SNAPSHOT} bookworm-security main" > /etc/apt/sources.list \
      && DEBIAN_FRONTEND=noninteractive apt-get update \
      && apt-get install -y --no-install-recommends git ca-certificates util-linux \
      && rm -rf /var/lib/apt/lists/* \
      && rm /var/cache/ldconfig/aux-cache /var/log/apt/history.log /var/log/apt/term.log /var/log/dpkg.log
# One image, both control-plane binaries; each deployment sets its command.
COPY --from=build /out/factory-gateway /usr/local/bin/factory-gateway
COPY --from=build /out/factoryd /usr/local/bin/factoryd
# factoryd runs it as a child for the chat's outline and uses
COPY --from=codemap /out/codemap /usr/local/bin/codemap
USER 65534:65534
EXPOSE 8081
ENTRYPOINT ["factory-gateway"]
