# Multi-stage image for the CW2 node. Build from the submission root (contains source/).
#
# Base images: the supplied file used Docker Hub (golang:1.27.3-bookworm). Docker
# Hub is blocked on the development network, so the defaults below pull the SAME
# official images from the AWS public mirror of Docker Official Images. Override
# with GO_IMAGE / RUNTIME_IMAGE if your lab uses Docker Hub. Record the digests
# printed by `docker images --digests` in the evidence.
ARG GO_IMAGE=public.ecr.aws/docker/library/golang:1.27.3-bookworm
ARG RUNTIME_IMAGE=public.ecr.aws/docker/library/debian:bookworm-slim

FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY source/go.mod source/go.sum ./
RUN go mod download
COPY source/ ./
# Generated gRPC bindings are committed (api/files/v1/*.pb.go); regenerate with
# source/scripts/generate-buf.sh. The build fails loudly if they are missing.
RUN test -f api/files/v1/files.pb.go && test -f api/files/v1/files_grpc.pb.go
ARG APP_PACKAGE=./cmd/node
# Deployment binary: static, cgo disabled. Race testing uses the targets below.
RUN CGO_ENABLED=0 go build -trimpath -o /out/node ${APP_PACKAGE}
RUN CGO_ENABLED=0 go build -trimpath -o /out/probe ./cmd/probe

# Ordinary regression + smoke tests under the race detector (cgo + gcc available here).
FROM build AS test
RUN go version && CGO_ENABLED=1 go test -race ./... -count=1 -timeout 120s

# Assessed feature tests under the race detector.
FROM build AS acceptance
RUN go version && CGO_ENABLED=1 go test -race -tags acceptance ./... -count=1 -timeout 180s

FROM ${RUNTIME_IMAGE} AS runtime
# 65532 is a non-root user. /data is created here with that owner, so a new
# named volume mounted on /data inherits the ownership (no root needed).
RUN mkdir -p /app /data && chown -R 65532:65532 /app /data
COPY --from=build /out/node /app/node
COPY --from=build /out/probe /app/probe
USER 65532:65532
WORKDIR /app
EXPOSE 8080 9090 7000 8443 9443 9444
ENTRYPOINT ["/app/node"]
