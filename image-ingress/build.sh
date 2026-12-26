#!/bin/sh
set -eu
cd "$(dirname "$0")"

# Compile only in WSL; one source fingerprint identifies both deployments.
GO_BIN=${GO_BIN:-/home/ye/.local/go/bin/go}
"$GO_BIN" test -race -timeout 40s ./...
"$GO_BIN" vet ./...
build_id=$(sha256sum *.go go.mod go.sum | sha256sum | cut -c1-16)
CGO_ENABLED=0 "$GO_BIN" build -trimpath -ldflags="-s -w -X main.buildID=$build_id" -o request-image-ingress .
tar -czf source.tar.gz -- *.go go.mod go.sum README.md build.sh deploy_upload.py openwrt.init sub2-image-ingress.service image-ingress.conf
sha256sum request-image-ingress
printf 'build=%s\n' "$build_id"
