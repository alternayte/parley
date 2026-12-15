# One image for the API, the socket endpoint, the dashboard, the worker and the operator commands (REQ-CORE-001).

# The web and Go stages run on the build machine and cross-compile, so a multi-arch build emulates only the runtime.
FROM --platform=$BUILDPLATFORM oven/bun:1.4-debian AS web
WORKDIR /src
COPY package.json bun.lock ./
COPY web/dashboard/package.json web/dashboard/
COPY sdk/client/package.json sdk/client/
COPY sdk/widget/package.json sdk/widget/
COPY sdk/react/package.json sdk/react/
COPY sdk/server/package.json sdk/server/
COPY examples/plain-html/package.json examples/plain-html/
COPY examples/vue/package.json examples/vue/
COPY examples/react/package.json examples/react/
COPY tests/e2e/package.json tests/e2e/
RUN bun install --frozen-lockfile
COPY api/openapi.json api/
COPY sdk/client sdk/client
COPY web/dashboard web/dashboard
RUN cd web/dashboard && bun run build

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS server
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
# The main module points at the Go server SDK through a replace; its tests use it.
COPY sdk/go/go.mod sdk/go/go.sum sdk/go/
RUN go mod download
COPY cmd cmd
COPY internal internal
COPY ee ee
COPY --from=web /src/internal/app/ui/dist internal/app/ui/dist
ARG VERSION=dev
# GO_TAGS=ee builds the Enterprise image (ee/, D-223); the default image has no ee code.
ARG GO_TAGS=""
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -tags "$GO_TAGS" -trimpath \
    -ldflags "-s -w -X github.com/alternayte/parley/internal/app.Version=${VERSION}" -o /out/parley ./cmd/parley

# The test fakes of §24.4 (parley fake serve) for the e2e stack and local trials; never in the release image.
FROM server AS server-fakes
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -tags fakes -trimpath -ldflags "-s -w -X github.com/alternayte/parley/internal/app.Version=${VERSION}" -o /out/parley ./cmd/parley

FROM debian:bookworm-slim AS runtime
# postgresql-client-17 (PGDG) gives parley backup and restore the pg_dump of the server's major version.
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates libimage-exiftool-perl qpdf wget postgresql-common \
 && /usr/share/postgresql-common/pgdg/apt.postgresql.org.sh -y \
 && apt-get install -y --no-install-recommends postgresql-client-17 \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 10001 --home-dir /data --shell /usr/sbin/nologin parley \
 && mkdir -p /data && chown parley /data

FROM runtime AS fakes
RUN mkdir -p /fakes && chown parley /fakes
COPY --from=server-fakes /out/parley /usr/local/bin/parley
USER parley
EXPOSE 9100 9101 9102 9103
HEALTHCHECK --interval=5s --timeout=3s --retries=10 CMD wget -q --spider http://localhost:9100/healthz || exit 1
ENTRYPOINT ["parley", "fake", "serve"]

FROM runtime
COPY --from=server /out/parley /usr/local/bin/parley
USER parley
WORKDIR /data
EXPOSE 8080 8081
HEALTHCHECK --interval=10s --timeout=3s --retries=5 CMD wget -q --spider http://localhost:8080/healthz || exit 1
ENTRYPOINT ["parley"]
CMD ["serve"]
