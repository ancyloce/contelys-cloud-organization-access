# Organization Access's binary alone, FROM scratch, under a non-root user.
FROM golang:1.27.0-alpine@sha256:4c9fe60190a2a3350ddc51de80d0224b8a6698d12bdfc999fee45ea9d6c46dbc AS build
ENV GOWORK=off CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN go build -trimpath -ldflags='-s -w' -o /out/organization-access ./cmd/organization-access

FROM scratch
COPY --from=build /out/organization-access /organization-access
USER 65532:65532
EXPOSE 8443
ENTRYPOINT ["/organization-access"]
CMD ["-config", "/etc/organization-access/config.yaml"]
HEALTHCHECK --interval=5s --timeout=3s --start-period=30s --retries=3 CMD ["/organization-access", "health", "-config", "/etc/organization-access/config.yaml"]
