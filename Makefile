# Toolwright Makefile. Lint and release tools run in pinned Docker images,
# so nothing extra needs to be installed on the host besides Go and Docker.

GOLANGCI_IMAGE   := golangci/golangci-lint:v2.15.0
GORELEASER_IMAGE := goreleaser/goreleaser:v2.20.5

PKG      := github.com/shariffcc/toolwright
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE     ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS  := -s -w \
	-X $(PKG)/internal/version.Version=$(VERSION) \
	-X $(PKG)/internal/version.Commit=$(COMMIT) \
	-X $(PKG)/internal/version.Date=$(DATE)

# Shared Docker volumes cache Go modules/build output between runs.
DOCKER_GO := docker run --rm \
	-v $(CURDIR):/src -w /src \
	-v toolwright-gomod:/go/pkg/mod \
	-v toolwright-gocache:/root/.cache

.PHONY: all build test cover vet fmt lint check gendocs brand release-snapshot test-deb test-apt test-integration check-name clean site apt-repo

all: check build

build: ## Build bin/tw for the host
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/tw ./cmd/tw

test: ## Run unit tests
	go test ./...

cover: ## Unit tests with coverage report
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1

vet:
	go vet ./...

fmt:
	gofmt -s -w .

lint: ## golangci-lint in Docker
	$(DOCKER_GO) $(GOLANGCI_IMAGE) golangci-lint run ./...

check: ## Everything that must pass before a commit
	go build ./...
	go vet ./...
	$(MAKE) lint
	go test ./...

gendocs: ## Generate man pages and shell completions into packaging/
	go run ./cmd/gendocs -out packaging

brand: ## Regenerate every logo asset in assets/brand from internal/brand
	go run ./cmd/brandgen -out assets/brand

release-snapshot: ## Build .deb/.tar.gz locally with goreleaser (no publish)
	$(DOCKER_GO) -e GOTOOLCHAIN=local $(GORELEASER_IMAGE) release --snapshot --clean

test-deb: ## Install dist/*.deb in fresh debian:12 and ubuntu:24.04 containers
	bash scripts/test-deb-install.sh debian:12 dist
	bash scripts/test-deb-install.sh ubuntu:24.04 dist

test-apt: ## Build the APT repo from dist/*.deb (throwaway key) and apt install from it in containers
	bash scripts/test-apt-repo.sh debian:12 dist
	bash scripts/test-apt-repo.sh ubuntu:24.04 dist

test-integration: build ## Run every command (incl. kill/delete) in debian:12 and ubuntu:24.04 containers
	bash scripts/integration-test.sh debian:12 bin/tw
	bash scripts/integration-test.sh ubuntu:24.04 bin/tw

check-name: ## Verify no Debian/Ubuntu package ships /usr/bin/tw (needs network)
	bash scripts/check-name-collision.sh debian:12
	bash scripts/check-name-collision.sh ubuntu:24.04

clean:
	rm -rf bin dist coverage.out packaging/man packaging/completions

site: ## Assemble the website (site/ + logo files) into _site/ for GitHub Pages
	rm -rf _site && mkdir -p _site/brand
	cp -r site/. _site/
	cp assets/brand/*.svg assets/brand/*.png assets/brand/favicon.ico _site/brand/
	touch _site/.nojekyll
	@# The APT repo needs the signing key; without it the site is built alone.
	@if [ -n "$$APT_GPG_PRIVATE_KEY" ]; then \
		bash scripts/build-apt-repo.sh _site; \
	else \
		echo "$${GITHUB_ACTIONS:+::notice::}APT_GPG_PRIVATE_KEY is not set: site built without the APT repository" >&2; \
	fi

apt-repo: ## Build only the signed APT repo into _site/ (needs APT_GPG_PRIVATE_KEY and gh)
	bash scripts/build-apt-repo.sh _site
