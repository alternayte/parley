# One image for the API, the socket endpoint, the dashboard, the worker and the operator commands (REQ-CORE-001).

FROM oven/bun:1.4-debian AS web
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

FROM golang:1.26-bookworm AS server
WORKDIR /src
COPY go.mod go.sum ./
# The main module points at the Go server SDK through a replace; its tests use it.
COPY sdk/go/go.mod sdk/go/go.sum sdk/go/
RUN go mod download
COPY cmd cmd
COPY internal internal
COPY --from=web /src/internal/app/ui/dist internal/app/ui/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/alternayte/parley/internal/app.Version=${VERSION}" -o /out/parley ./cmd/parley

FROM debian:bookworm-slim
# postgresql-client-17 (PGDG) gives parley backup and restore the pg_dump of the server's major version.
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates libimage-exiftool-perl qpdf wget postgresql-common \
 && /usr/share/postgresql-common/pgdg/apt.postgresql.org.sh -y \
 && apt-get install -y --no-install-recommends postgresql-client-17 \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 10001 --home-dir /data --shell /usr/sbin/nologin parley \
 && mkdir -p /data && chown parley /data
COPY --from=server /out/parley /usr/local/bin/parley
USER parley
WORKDIR /data
EXPOSE 8080 8081
HEALTHCHECK --interval=10s --timeout=3s --retries=5 CMD wget -q --spider http://localhost:8080/healthz || exit 1
ENTRYPOINT ["parley"]
CMD ["serve"]
