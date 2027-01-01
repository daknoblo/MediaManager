# MediaManager — developer Makefile
#
# Common tasks for building, generating assets and running locally.

BINARY      := bin/mediamanager
PKG         := ./...
TEMPL       := go tool templ
TAILWIND    := ./bin/tailwindcss
TAILWIND_VERSION := v3.4.19
CSS_INPUT   := internal/web/assets/input.css
CSS_OUTPUT  := internal/web/assets/static/app.css

VERSION ?= $(shell date -u +%Y%m%d-%H%M)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

SEED_OUT ?= appdata
COVERAGE_DIR ?= coverage

# Passed through the environment rather than expanded into the recipe, so
# multi-line release notes survive instead of breaking the shell command.
export MESSAGE
export NOTES
export PUSH

ifeq ($(SEED_FORCE),1)
SEED_FORCE_FLAG := -force
endif

LDFLAGS := -s -w \
	-X github.com/daknoblo/MediaManager/internal/version.Version=$(VERSION) \
	-X github.com/daknoblo/MediaManager/internal/version.Commit=$(COMMIT) \
	-X github.com/daknoblo/MediaManager/internal/version.Date=$(DATE)

.PHONY: all generate openapi css build run test coverage vet tidy tools clean docker docs-version seed demo screenshots layout-check release

all: generate css build

## Download the Tailwind standalone binary (run once). templ is a Go tool
## dependency and needs no installation.
tools: $(TAILWIND)

# Fetch the platform-matching Tailwind standalone build. CI downloads its own
# copy, so this only has to cover developer machines.
$(TAILWIND):
	@mkdir -p $(dir $(TAILWIND))
	@os=$$(uname -s); arch=$$(uname -m); \
	case "$$os" in \
		Darwin) plat=macos;; \
		Linux)  plat=linux;; \
		*) echo "unsupported OS '$$os' — download Tailwind $(TAILWIND_VERSION) manually to $(TAILWIND)"; exit 1;; \
	esac; \
	case "$$arch" in \
		arm64|aarch64) cpu=arm64;; \
		x86_64|amd64)  cpu=x64;; \
		*) echo "unsupported architecture '$$arch' — download Tailwind $(TAILWIND_VERSION) manually to $(TAILWIND)"; exit 1;; \
	esac; \
	url="https://github.com/tailwindlabs/tailwindcss/releases/download/$(TAILWIND_VERSION)/tailwindcss-$$plat-$$cpu"; \
	echo "downloading tailwindcss $(TAILWIND_VERSION) ($$plat-$$cpu)"; \
	curl -fsSL "$$url" -o $(TAILWIND)
	@chmod +x $(TAILWIND)

## Generate Go code from .templ files.
generate:
	$(TEMPL) generate

## Write the description of the HTTP interface from its operations.
openapi:
	go test ./internal/api -run TestDescriptionIsCurrent -update

## Compile the Tailwind CSS into the embedded static output.
css: $(TAILWIND)
	$(TAILWIND) -c tailwind.config.js -i $(CSS_INPUT) -o $(CSS_OUTPUT) --minify

## Build the static binary.
build:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY) ./cmd/mediamanager

## Run locally on 127.0.0.1 with a test account instead of Cloudflare Access.
run: build
	MM_AUTH_MODE=dev $(BINARY)

## Fill a database with a synthetic scan run so the UI can be reviewed without a
## Jellyfin server, e.g. `make seed` or `make seed SEED_OUT=/tmp/mediamanager`. Refuses
## to clobber an existing database unless SEED_FORCE=1.
seed:
	go run ./cmd/seed -out "$(SEED_OUT)" $(SEED_FORCE_FLAG)

## Show the interface with invented data on http://127.0.0.1:8099. `make demo OUT=dist/demo`
## writes the pages as files instead; nothing is published.
demo:
	go run ./cmd/demo $(if $(OUT),-out "$(OUT)")

## Take the pictures of the documentation from the demo. Needs Node.js and Chromium, Chrome
## or Edge.
screenshots:
	@bash scripts/demo-browser.sh scripts/screenshots.mjs docs/images

## Compare the edges of header, menu and content on every page of the demo, in several widths
## and both languages. Needs the same as the pictures.
layout-check:
	@bash scripts/demo-browser.sh scripts/layout-check.mjs
	@bash scripts/demo-browser.sh scripts/menu-check.mjs
	@bash scripts/demo-browser.sh scripts/search-check.mjs

## Point the pinned image examples in the docs at a release, e.g.
## `make docs-version VERSION=1.3.0`. Update through a PR after publishing;
## CI verifies that pinned versions have tags approved on main.
docs-version:
	@echo "$(VERSION)" | grep -qE '^[0-9]+\.[0-9]+\.[0-9]+$$' \
		|| (echo "usage: make docs-version VERSION=X.Y.Z (got '$(VERSION)')" && exit 1)
	@files=$$(grep -rlE 'ghcr\.io/daknoblo/mediamanager:v?[0-9]+\.[0-9]+\.[0-9]+' README.md docs/ || true); \
	test -n "$$files" || (echo "error: no pinned image version found in README.md or docs/" && exit 1); \
	sed -i.bak -E 's|(ghcr\.io/daknoblo/mediamanager:)v?[0-9]+\.[0-9]+\.[0-9]+|\1$(VERSION)|g' $$files
	@find README.md docs -name '*.bak' -delete
	@echo "docs now pin $(VERSION)"

## Tag the clean, approved origin/main commit. No branch commits are created.
##
##   make release BUMP=patch          # stable fix, 1.2.1 -> 1.2.2
##   make release BUMP=minor          # stable feature, 1.2.1 -> 1.3.0
##   make release VERSION=2.0.0       # explicit version
##
## The tag annotation becomes the body of the GitHub Release: $$EDITOR opens
## for it unless you pass MESSAGE="one line" or NOTES=path/to/notes.md.
## Pushing stays manual unless PUSH=1.
release:
	@bash scripts/check-release-ready.sh
	@set -e; \
	v="$(VERSION)"; \
	if [ -n "$(BUMP)" ]; then \
		last=$$(git tag --merged HEAD --list | sed 's/^v//' | grep -E '^[0-9]+\.[0-9]+\.[0-9]+$$' | sort -V | tail -n1); \
		[ -n "$$last" ] || last=0.0.0; \
		v=$$(echo "$$last" | awk -F. -v part="$(BUMP)" '\
			part=="major" { printf "%d.0.0", $$1+1 } \
			part=="minor" { printf "%d.%d.0", $$1, $$2+1 } \
			part=="patch" { printf "%d.%d.%d", $$1, $$2, $$3+1 }'); \
		[ -n "$$v" ] || { echo "usage: make release BUMP=major|minor|patch (got '$(BUMP)')"; exit 1; }; \
		echo "$$last -> $$v"; \
	fi; \
	echo "$$v" | grep -qE '^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$$' \
		|| { echo "usage: make release BUMP=major|minor|patch or VERSION=X.Y.Z (got '$$v')"; exit 1; }; \
	if git rev-parse -q --verify "refs/tags/$$v" >/dev/null || \
		git rev-parse -q --verify "refs/tags/v$$v" >/dev/null; then \
		echo "error: tag $$v already exists"; exit 1; \
	fi; \
	if [ -n "$$NOTES" ]; then \
		[ -f "$$NOTES" ] || { echo "error: NOTES file '$$NOTES' not found"; exit 1; }; \
		git tag -a --cleanup=verbatim "$$v" -F "$$NOTES"; \
	elif [ -n "$$MESSAGE" ]; then \
		git tag -a --cleanup=verbatim "$$v" -m "$$MESSAGE"; \
	else \
		git tag -a "$$v"; \
	fi; \
	echo; \
	if [ "$$PUSH" = 1 ]; then \
		git push origin "refs/tags/$$v"; \
	else \
		echo "tag $$v created. Publish with:"; \
		echo "  git push origin refs/tags/$$v"; \
	fi

## Run tests.
test:
	go test $(PKG)
	node --test scripts/*.cjs
	bash scripts/test-release-channels.sh

## Measure cross-package coverage, with a separate handwritten-code report.
coverage:
	bash scripts/coverage.sh "$(COVERAGE_DIR)"

## Static analysis.
vet:
	go vet $(PKG)

## Tidy modules.
tidy:
	go mod tidy

## Build the Docker image.
docker:
	docker build \
		--build-arg VERSION=$(VERSION) \
		--build-arg COMMIT=$(COMMIT) \
		--build-arg DATE=$(DATE) \
		-t mediamanager:$(VERSION) .

clean:
	rm -rf bin out dist
