GO ?= go
BIN ?= bin/jobmate
CGO_ENABLED := 0
export CGO_ENABLED

.PHONY: build vet lint nilaway test fuzz check clean

build:
	$(GO) build -trimpath -o $(BIN) ./cmd/jobmate

vet:
	$(GO) vet ./...

lint:
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run ./...; \
	else \
		echo "SKIP: golangci-lint not installed (see https://golangci-lint.run/docs/welcome/install/)"; \
	fi

nilaway:
	@if command -v nilaway >/dev/null 2>&1; then \
		nilaway -test=false ./...; \
	else \
		echo "SKIP: nilaway not installed (go install go.uber.org/nilaway/cmd/nilaway@latest)"; \
	fi

test:
	CGO_ENABLED=1 $(GO) test -race -shuffle=on -count=1 ./...

check:
	./scripts/check.sh

clean:
	rm -rf bin
