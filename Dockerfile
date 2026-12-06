# vaultmcp: one static binary on a distroless base (no shell, no package
# manager), running as a non-root user. See deploy/ for a compose file
# with Caddy in front.

FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/vaultmcp ./cmd/vaultmcp

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/vaultmcp /vaultmcp
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/vaultmcp"]
CMD ["-config", "/config/vaultmcp.yaml", "http"]
