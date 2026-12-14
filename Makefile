BINARY_NAME := kind-eks
BUILD_DIR := build
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
INSTALL_DIR ?= $(shell go env GOPATH)/bin
LDFLAGS := -ldflags "-X github.com/blairham/kind-eks/command.Version=$(VERSION)"
IMAGE ?= kind-eks:$(VERSION)

.PHONY: all build install image test fmt vet tidy clean check docs

all: build

build:
	@mkdir -p $(BUILD_DIR)
	go build $(LDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/kind-eks

install:
	GOBIN=$(INSTALL_DIR) go install $(LDFLAGS) ./cmd/kind-eks

# The image runs the pod identity webhook and agent and the load balancer controller and proxies. Its tag is the
# version, which is what `kind-eks create` looks for by default.
image:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE) -t kind-eks:dev .

test:
	go test -race ./...

fmt:
	go tool gofumpt -w . 2>/dev/null || gofmt -w .

vet:
	go vet ./...

tidy:
	go mod tidy

# docs/cli.md is the commands' own help; regenerate it after changing a command.
docs:
	UPDATE_CLI_REFERENCE=1 go test ./command -run TestCLIReferenceIsCurrent -count=1

clean:
	rm -rf $(BUILD_DIR) coverage.out coverage.html

# There is no lint target: golangci-lint runs as a pre-commit hook.
check: vet test
