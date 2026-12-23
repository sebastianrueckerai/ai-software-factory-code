# Every outside image comes from the factory's store by the digest
# upstream-images.txt pins (roadmap 203). A build with no login to the
# store (a local one) passes UPSTREAM= and pulls the same digests from
# their upstreams. The load test's model is this package and the standard
# library only, so the stage fetches nothing: GOPROXY=off leaves a build
# that reached for a module failing, and the image's runtime stage is
# scratch, so the build image is the only one to pin.
ARG UPSTREAM=git.aisoftwarefactory.world/upstream/
FROM ${UPSTREAM}docker.io/library/golang:1.26.12@sha256:f428f2b6fd3eba673d716c52be465c3881127a51c1b4ebe3d6e21dc19a27530d AS build
# roadmap 232: this stage's only clock is the commit's; ci.yml passes
# --build-arg SOURCE_DATE_EPOCH=<commit time> so a content-identical tree
# builds the same digest at any wall-clock time.
ARG SOURCE_DATE_EPOCH
ENV SOURCE_DATE_EPOCH=$SOURCE_DATE_EPOCH \
    GOPROXY=off
WORKDIR /src
COPY go.mod go.sum ./
# Go telemetry off before the first go call: its counter files carry the
# build's date, and `go telemetry off` would date its mode file too; an
# undated "off" is the same mode.
RUN mkdir -p "$HOME/.config/go/telemetry" && printf off > "$HOME/.config/go/telemetry/mode"
COPY cmd/fake-provider/ cmd/fake-provider/
COPY internal/fakemodel/ internal/fakemodel/
COPY internal/textutil/ internal/textutil/
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/fake-provider ./cmd/fake-provider
FROM scratch
LABEL org.opencontainers.image.source=https://git.aisoftwarefactory.world/sf/ai-software-factory-code
COPY --from=build /out/fake-provider /usr/local/bin/fake-provider
COPY --from=build /src/cmd/fake-provider/testdata/ /testdata/
USER 65534:65534
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/fake-provider", "-listen", ":8080", "-answers", "/testdata"]
