#!/usr/bin/env bash
set -euo pipefail

GO_BIN="${GO:-go}"
if ! command -v "$GO_BIN" >/dev/null 2>&1 && [[ -x /usr/local/go/bin/go ]]; then
  GO_BIN="/usr/local/go/bin/go"
else
  GO_BIN="$(command -v "$GO_BIN")"
fi
GO_DIR="$(dirname "$GO_BIN")"
GOPATH_BIN="$("$GO_BIN" env GOPATH)/bin"
export PATH="$GO_DIR:$GOPATH_BIN:$PATH"
GOFMT_BIN="$GO_DIR/gofmt"

echo "==> gofmt check"
unformatted="$("$GOFMT_BIN" -l .)"
if [[ -n "$unformatted" ]]; then
  echo "unformatted Go files:"
  echo "$unformatted"
  exit 1
fi

echo "==> go vet"
CGO_ENABLED=0 "$GO_BIN" vet ./...

echo "==> golangci-lint"
if command -v golangci-lint >/dev/null 2>&1; then
  golangci-lint run ./...
else
  echo "SKIP: golangci-lint not installed"
fi

echo "==> nilaway"
if command -v nilaway >/dev/null 2>&1; then
  nilaway -test=false ./...
else
  echo "SKIP: nilaway not installed"
fi

echo "==> go test -race -shuffle=on"
CGO_ENABLED=1 "$GO_BIN" test -race -shuffle=on -count=1 ./...

echo "==> static build (CGO_ENABLED=0)"
CGO_ENABLED=0 "$GO_BIN" build -trimpath -o bin/jobmate ./cmd/jobmate

echo "==> checks passed"
