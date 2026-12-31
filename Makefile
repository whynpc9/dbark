export CGO_ENABLED := 0
TAGS ?=

.PHONY: build test integration integration-dm8 cross
build:
	go build -trimpath -mod=readonly -tags="$(TAGS)" -o bin/ ./cmd/...

test:
	go test -mod=readonly -tags="$(TAGS)" ./...

integration:
	DBARK_INTEGRATION=1 go test -mod=readonly -count=1 -timeout=15m -v ./...

integration-dm8:
	DBARK_DM8_INTEGRATION=1 go test -tags=dm8 -mod=readonly -count=1 -timeout=10m -v ./...

cross:
	@set -e; for os in linux windows darwin; do \
		for arch in amd64 arm64; do \
			echo "Building $$os/$$arch"; \
			GOOS=$$os GOARCH=$$arch go build -trimpath -mod=readonly -tags="$(TAGS)" -o bin/$$os-$$arch/ ./cmd/...; \
		done; \
	done
	go run -mod=readonly -tags="$(TAGS)" ./internal/cmd/probe-builds > bin/probe-builds.json
