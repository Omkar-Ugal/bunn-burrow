FROM --platform=$BUILDPLATFORM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG GIT_COMMIT=unknown
ARG BUILD_DATE=unknown

RUN --mount=type=cache,target=/root/.cache/go-build \
    GOWORK=off CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
    go build -trimpath \
    -ldflags="-s -w -X github.com/Bunn-Burrow/bunn-terminal/terminal-runtime/internal/version.Version=${VERSION} -X github.com/Bunn-Burrow/bunn-terminal/terminal-runtime/internal/version.GitCommit=${GIT_COMMIT} -X github.com/Bunn-Burrow/bunn-terminal/terminal-runtime/internal/version.BuildDate=${BUILD_DATE}" \
    -o /out/bunn ./cmd/bunn

RUN mkdir -p /out/home /out/workspace /out/tmp \
    && chown 65532:65532 /out/home /out/workspace \
    && chmod 1777 /out/tmp

FROM scratch

ARG VERSION=dev
ARG GIT_COMMIT=unknown
ARG BUILD_DATE=unknown

COPY --from=build /out/bunn /bunn
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=65532:65532 /out/home /home/bunn
COPY --from=build --chown=65532:65532 /out/workspace /workspace
COPY --from=build /out/tmp /tmp

ENV HOME=/home/bunn
ENV TMPDIR=/tmp
ENV SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt

WORKDIR /workspace
USER 65532:65532
ENTRYPOINT ["/bunn"]
CMD ["--help"]

LABEL org.opencontainers.image.source="https://github.com/Bunn-Burrow/bunn-terminal"
LABEL org.opencontainers.image.title="Bunn Terminal CLI"
LABEL org.opencontainers.image.description="Bunn Terminal CLI distribution image; does not bundle Firecracker runtime artifacts"
LABEL org.opencontainers.image.version="${VERSION}"
LABEL org.opencontainers.image.revision="${GIT_COMMIT}"
LABEL org.opencontainers.image.created="${BUILD_DATE}"
