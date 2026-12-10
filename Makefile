VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
IMAGE   ?= ghcr.io/rhapsody008/zy-ndk-demo
DATA_DIR ?= ./data
PORT    ?= 8080

.PHONY: run test lint docker-build docker-push

run: ## run the app locally against ./data
	DATA_DIR=$(DATA_DIR) PORT=$(PORT) go run -ldflags "-X main.version=$(VERSION)" ./cmd/server

test:
	go test ./...

lint:
	go vet ./...
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)

docker-build:
	docker build --target app --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) -t $(IMAGE):latest .

docker-push:
	docker buildx build --platform linux/amd64,linux/arm64 --build-arg VERSION=$(VERSION) \
	  -t $(IMAGE):$(VERSION) -t $(IMAGE):latest --push .
