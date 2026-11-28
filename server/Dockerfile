# ── Backend ───────────────────────────────────────────────────────────────────
FROM golang:bookworm AS backend
WORKDIR /src
ENV GOTOOLCHAIN=auto
COPY go.mod go.sum ./
COPY trellis/ /trellis/
RUN sed -i 's|replace trellis => ../trellis|replace trellis => /trellis|' go.mod
RUN go mod download
COPY . .
ARG BUILD_COMMIT=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X trellis.BuildCommit=${BUILD_COMMIT}" -o /out/piano .

# ── Runtime ───────────────────────────────────────────────────────────────────
FROM debian:bookworm-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/*
COPY --from=backend /out/piano /usr/local/bin/piano
# Saxy's bar editor (one implementation, theirs), built by deploy.sh from the pinned saxy2 commit
# (../.barpencil-version) before the files are sent: the image build has no access to that repo.
COPY bin/barpencil /usr/local/bin/barpencil

ENV PIANO_DATA_DIR=/data
ENV PIANO_LIBRARY_DIR=/library
ENV PIANO_HTTP_PORT=8080
ENV BARPENCIL=/usr/local/bin/barpencil
WORKDIR /data
VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD ["/usr/local/bin/piano", "--healthcheck"]

CMD ["/usr/local/bin/piano"]
