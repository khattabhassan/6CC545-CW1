# Generates the gRPC bindings with buf (a pure-Go protobuf compiler fetched
# through the Go module proxy) instead of a separately downloaded protoc.
# Run from anywhere; output is committed (api/files/v1/*.pb.go).
$ErrorActionPreference = "Stop"
Push-Location (Join-Path $PSScriptRoot "..")
$oldGoBin = $env:GOBIN; $oldPath = $env:PATH
try {
    $env:GOBIN = Join-Path (Get-Location) "bin/tools"
    New-Item -ItemType Directory -Force $env:GOBIN | Out-Null
    $env:PATH = "$($env:GOBIN);$env:PATH"
    go install github.com/bufbuild/buf/cmd/buf@v1.76.0;               if ($LASTEXITCODE) { throw "buf install failed" }
    go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6;   if ($LASTEXITCODE) { throw "protoc-gen-go install failed" }
    go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1;   if ($LASTEXITCODE) { throw "protoc-gen-go-grpc install failed" }
    buf --version; protoc-gen-go --version; protoc-gen-go-grpc --version
    buf generate;                                                      if ($LASTEXITCODE) { throw "generation failed" }
    go mod tidy;                                                       if ($LASTEXITCODE) { throw "tidy failed" }
    go mod verify;                                                     if ($LASTEXITCODE) { throw "verify failed" }
} finally { $env:GOBIN = $oldGoBin; $env:PATH = $oldPath; Pop-Location }
