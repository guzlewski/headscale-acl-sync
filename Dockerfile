# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download && go mod verify

COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS TARGETARCH REVISION
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -buildvcs=false -ldflags="-s -w -buildid= -X main.revision=$REVISION" -o /out/acl-sync ./cmd/acl-sync

FROM scratch AS runtime

COPY --link --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --link --from=build /out/acl-sync /acl-sync

USER 65534:65534

HEALTHCHECK --interval=1m --timeout=5s --start-period=2m --start-interval=2s \
    CMD ["/acl-sync", "healthcheck"]

ENTRYPOINT ["/acl-sync"]
