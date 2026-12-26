BINARY_NAME := kind-aws
# kind-eks is the pre-rename name, laid down as a symlink beside kind-aws so it keeps working.
ALIAS_NAME := kind-eks
BUILD_DIR := build
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
INSTALL_DIR ?= $(shell go env GOPATH)/bin
LDFLAGS := -ldflags "-X github.com/blairham/kind-aws/command.Version=$(VERSION)"
IMAGE ?= kind-aws:$(VERSION)
# The repository holds two Go modules: kind-aws and its add-on bundle (addons/, required at its
# tagged release; go.work uses the local copy). `go test ./...` at the root reaches only the first.
MODULES := . addons

.PHONY: all build install image test e2e fmt vet tidy clean check docs

all: build

build:
	@mkdir -p $(BUILD_DIR)
	go build $(LDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/kind-aws
	ln -sf $(BINARY_NAME) $(BUILD_DIR)/$(ALIAS_NAME)

install:
	GOBIN=$(INSTALL_DIR) go install $(LDFLAGS) ./cmd/kind-aws
	ln -sf $(BINARY_NAME) $(INSTALL_DIR)/$(ALIAS_NAME)

# The image runs the pod identity webhook and agent and the load balancer controller and proxies. Its tag is the
# version, which is what `kind-aws create` looks for by default.
image:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE) -t kind-aws:dev .

test:
	@for m in $(MODULES); do (cd $$m && go test -race ./...) || exit 1; done

# Real kind clusters, made and deleted: needs docker and the image (make build image). CI runs it (e2e.yml).
e2e:
	KIND_AWS_E2E=1 go test ./e2e -count=1 -v -timeout 35m

fmt:
	go tool gofumpt -w . 2>/dev/null || gofmt -w .

vet:
	@for m in $(MODULES); do (cd $$m && go vet ./...) || exit 1; done

tidy:
	@for m in $(MODULES); do (cd $$m && go mod tidy) || exit 1; done

# docs/cli.md is the commands' own help; regenerate it after changing a command.
docs:
	UPDATE_CLI_REFERENCE=1 go test ./command -run TestCLIReferenceIsCurrent -count=1

clean:
	rm -rf $(BUILD_DIR) coverage.out coverage.html

# There is no lint target: golangci-lint runs as a pre-commit hook.
check: vet test
