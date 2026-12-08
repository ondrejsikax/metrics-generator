VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
LDFLAGS := -s -w -X github.com/ondrejsikax/metrics-generator/cmd.version=$(VERSION) -X github.com/ondrejsikax/metrics-generator/cmd.commit=$(COMMIT)
IMAGE ?= ghcr.io/ondrejsikax/metrics-generator

.PHONY: build run test lint docker training-up training-down

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o metrics-generator .

run:
	go run . $(ARGS)

test:
	go test -race ./...

lint:
	gofmt -l . | (! grep .)
	go vet ./...

docker:
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t $(IMAGE):$(VERSION) .

training-up:
	docker compose -f training/docker-compose.yml up -d --build

training-down:
	docker compose -f training/docker-compose.yml down
