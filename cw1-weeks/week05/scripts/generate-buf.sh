#!/bin/sh
# Generates the gRPC bindings with buf (see generate-buf.ps1).
set -eu
cd "$(dirname "$0")/.."
export GOBIN="$(pwd)/bin/tools"; export PATH="$GOBIN:$PATH"
go install github.com/bufbuild/buf/cmd/buf@v1.76.0
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1
buf --version; protoc-gen-go --version; protoc-gen-go-grpc --version
buf generate
go mod tidy
go mod verify
