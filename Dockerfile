# vaultmcp: one static binary on an empty base (scratch: no shell, no
# package manager, no files but the binary), running as a non-root user.
# The time zone database is built into the binary (time/tzdata); the server
# makes no outbound connections, so it needs no CA certificates.
# See deploy/ for a compose file with Caddy in front. Published images:
# ghcr.io/tochka/vaultmcp (built by .github/workflows/image.yml).

# The build stage runs on the builder's own platform and cross-compiles for
# the target one (Go needs no emulator for that), so a multi-arch build
# (linux/amd64 + linux/arm64, see .github/workflows/image.yml) stays fast.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/vaultmcp ./cmd/vaultmcp

FROM scratch
COPY --from=build /out/vaultmcp /vaultmcp
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/vaultmcp"]
CMD ["-config", "/config/vaultmcp.yaml", "http"]
