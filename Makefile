BINARY_NAME := tarn
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.1.0)-dev
BUILD_DIR := ./build
GO_FILES := $(shell git ls-files '*.go')
LDFLAGS := -ldflags "-s -w -X github.com/aircwo-systems/tarn/internal/cli.version=$(VERSION)"
PROXY_LDFLAGS := -ldflags "-s -w"

.PHONY: all build build-lite secrets-proxy db-proxy start run clean test lint fmt vet ui-install ui-dev ui-build docker-build docker-build-ui docker-run

all: build

build: secrets-proxy db-proxy
	@mkdir -p $(BUILD_DIR)
	go build -trimpath $(LDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/tarn

build-lite:
	@mkdir -p $(BUILD_DIR)
	go build -trimpath $(LDFLAGS) -tags lite -o $(BUILD_DIR)/$(BINARY_NAME)-lite ./cmd/tarn

secrets-proxy:
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath $(PROXY_LDFLAGS) -o $(BUILD_DIR)/secrets-proxy-linux ./cmd/secrets-proxy
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath $(PROXY_LDFLAGS) -o $(BUILD_DIR)/secrets-proxy-linux-arm64 ./cmd/secrets-proxy

db-proxy:
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath $(PROXY_LDFLAGS) -o $(BUILD_DIR)/db-proxy-linux ./cmd/db-proxy
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath $(PROXY_LDFLAGS) -o $(BUILD_DIR)/db-proxy-linux-arm64 ./cmd/db-proxy

start: build
	$(BUILD_DIR)/$(BINARY_NAME) start

run: build
	$(BUILD_DIR)/$(BINARY_NAME) start

install:
	go install $(LDFLAGS) ./cmd/tarn

clean:
	rm -rf $(BUILD_DIR)
	go clean

test: secrets-proxy db-proxy
	go test ./... -v -race

test-short:
	go test ./... -short

lint:
	golangci-lint run ./...

fmt:
	gofmt -s -w $(GO_FILES)

vet:
	go vet ./...

# Development helpers
dev: build
	$(BUILD_DIR)/$(BINARY_NAME) start --port 4566

docker-build:
	docker build --build-arg VERSION=$(VERSION) -t tarn:$(VERSION) .

docker-build-ui:
	docker build --build-arg TARN_BUILD_UI=true --build-arg VERSION=$(VERSION) -t tarn:$(VERSION)-ui .

docker-run:
	docker run -p 4566:4566 -v /var/run/docker.sock:/var/run/docker.sock tarn:$(VERSION)

ui-install:
	cd ui && bun install

ui-dev:
	cd ui && bun run dev

ui-build:
	cd ui && bun run build
	find internal/api/ui-dist -mindepth 1 ! -name .gitkeep -delete
	cp -R ui/build/. internal/api/ui-dist/
	./scripts/compress-ui.sh internal/api/ui-dist
	@# The build's 200.html is SvelteKit's SPA fallback and has to be embedded,
	@# so unlike the CI placeholder it cannot simply be skipped. What must not
	@# happen is it being committed over that placeholder: a checkout would
	@# then ship a shell referencing _app assets it does not have. Mark it
	@# skip-worktree so a local build never shows up as a pending change.
	@git update-index --skip-worktree internal/api/ui-dist/200.html 2>/dev/null || \
		echo "note: not a git checkout; the built 200.html will show as modified"
