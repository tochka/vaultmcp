# vaultmcp: one static binary on an empty base (scratch: no shell, no
# package manager, no files but the binary), running as a non-root user.
# The time zone database is built into the binary (time/tzdata); the server
# makes no outbound connections, so it needs no CA certificates.
# See deploy/ for a compose file with Caddy in front.

FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/vaultmcp ./cmd/vaultmcp

FROM scratch
COPY --from=build /out/vaultmcp /vaultmcp
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/vaultmcp"]
CMD ["-config", "/config/vaultmcp.yaml", "http"]
