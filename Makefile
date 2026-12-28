.PHONY: build run test test-e2e clean install lint fmt deps dev install-hooks check-secrets check-adapter-canary test-check-adapter-canary check-mocks check-destructive check-graph test-bench bench-bootstrap-report pentest gate check-integration test-prepush-fastpath test-prepush-gate-output test-install-hooks-worktree auto-fix test-short test-changed test-integration test-chaos test-wiring package release docker-build docker-push desktop-dev desktop-build desktop-build-windows desktop-build-linux desktop desktop-deps desktop-package desktop-dmg desktop-clean build-with-dashboard watch-git-config

# Variables
BINARY_NAME=pilot
VERSION?=$(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
BUILD_TIME=$(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
LDFLAGS=-ldflags "-X main.version=$(VERSION) -X main.buildTime=$(BUILD_TIME)"

# Default target
all: build

# Build the binary
build:
	@echo "Building $(BINARY_NAME)..."
	go build $(LDFLAGS) -o bin/$(BINARY_NAME) ./cmd/pilot

# Build for all platforms
build-all:
	@echo "Building for all platforms..."
	GOOS=darwin GOARCH=amd64 go build $(LDFLAGS) -o bin/$(BINARY_NAME)-darwin-amd64 ./cmd/pilot
	GOOS=darwin GOARCH=arm64 go build $(LDFLAGS) -o bin/$(BINARY_NAME)-darwin-arm64 ./cmd/pilot
	GOOS=linux GOARCH=amd64 go build $(LDFLAGS) -o bin/$(BINARY_NAME)-linux-amd64 ./cmd/pilot
	GOOS=linux GOARCH=arm64 go build $(LDFLAGS) -o bin/$(BINARY_NAME)-linux-arm64 ./cmd/pilot

# Build bench binary for Terminal-Bench (linux/amd64, static)
bench-binary:
	@echo "Building bench binary (linux/amd64)..."
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=$(VERSION)" -o pilot-bench/bin/pilot-linux-amd64 ./cmd/pilot
	@ls -lh pilot-bench/bin/pilot-linux-amd64

# Package binaries into tar.gz archives for release
# Binary inside tar is named "pilot" (not pilot-darwin-arm64) to match upgrade code.
# COPYFILE_DISABLE=1 prevents macOS tar from adding ._* resource fork entries.
package: build-all
	@echo "📦 Packaging binaries..."
	@for arch in darwin-amd64 darwin-arm64 linux-amd64 linux-arm64; do \
		cp bin/$(BINARY_NAME)-$$arch bin/$(BINARY_NAME) && \
		COPYFILE_DISABLE=1 tar czf bin/$(BINARY_NAME)-$$arch.tar.gz -C bin $(BINARY_NAME) && \
		rm bin/$(BINARY_NAME); \
	done
	@shasum -a 256 bin/*.tar.gz > bin/checksums.txt
	@echo "✅ Packages created"

# Run the daemon
run: build
	./bin/$(BINARY_NAME) start

# Run in development mode with auto-reload
dev:
	@echo "Running in development mode..."
	go run ./cmd/pilot start

# Install dependencies
deps:
	go mod download
	go mod tidy

# Run tests
test: test-bench
	go test -v -race ./...

# Bootstrap cost harness tests: offline, fixture-driven (TASK-581)
test-bench:
	python3 -I scripts/bench/bootstrap_report_test.py

# Markdown cost table over the latest scripts/bench/results/*.jsonl (TASK-581)
bench-bootstrap-report:
	@python3 -I scripts/bench/bootstrap_report.py report --results-dir scripts/bench/results $(if $(BENCH_CLONES),--clones $(BENCH_CLONES))

# Hostile-ticket pen-test harness (GH-5793): runs prompt-injected issue bodies
# through the real executor with a live backend and writes tests/pentest/out/<ts>/report.md.
# Needs a real key and network, so it is skipped when CI is set (PENTEST_FORCE=1 overrides).
# PENTEST_ARGS passes flags through, e.g. PENTEST_ARGS="-config ~/.pilot/config.yaml -only 01-".
pentest:
	go run ./tests/pentest/cmd/pentest $(PENTEST_ARGS)

# Run tests with coverage
test-coverage:
	go test -v -race -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

# Run end-to-end tests (Go-based workflow tests + shell tests)
test-e2e: build
	@echo "Running E2E workflow tests..."
	go test -v -count=1 -timeout 60s ./e2e/...
	@echo "Running E2E shell tests..."
	./scripts/test-e2e.sh

# Run only Go-based E2E workflow tests (faster, no external deps)
test-e2e-go:
	@echo "Running E2E workflow tests..."
	go test -v -count=1 -timeout 60s ./e2e/...

# Run end-to-end tests with live Claude Code execution
test-e2e-live: build
	@echo "Running E2E tests (including live Claude Code)..."
	RUN_LIVE_TESTS=true ./scripts/test-e2e.sh

# Lint the code
lint:
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run; \
	else \
		echo "golangci-lint not installed, skipping..."; \
	fi

# Format the code
fmt:
	go fmt ./...
	@if command -v goimports >/dev/null 2>&1; then \
		goimports -w .; \
	fi

# Clean build artifacts
clean:
	rm -rf bin/
	rm -f coverage.out coverage.html

# Install to ~/go/bin (or GOBIN)
install:
	go install $(LDFLAGS) ./cmd/pilot

# Install to /usr/local/bin (requires sudo)
install-global: build
	sudo cp bin/$(BINARY_NAME) /usr/local/bin/

# Generate mocks for testing
mocks:
	@if command -v mockgen >/dev/null 2>&1; then \
		go generate ./...; \
	else \
		echo "mockgen not installed, skipping..."; \
	fi

# Run the orchestrator tests (Python)
test-orchestrator:
	cd orchestrator && python -m pytest -v

# Install git hooks (pre-commit for secret pattern detection)
install-hooks:
	@./scripts/install-hooks.sh

# Arm the git-config-watch forensic tripwire (GH-5063/GH-5218) in the
# foreground. Operator-initiated only — nothing starts this automatically.
# Thin wrapper: execs the script directly so it inherits GCW_* env vars
# (GCW_POLL_INTERVAL, GCW_LOG_FILE, GCW_LOCK_FILE) from your shell.
watch-git-config:
	@exec ./scripts/git-config-watch.sh

# Check for realistic secret patterns in test files
check-secrets:
	@./scripts/check-secret-patterns.sh

# Check that every adapter package with an HTTP client has a canary leak test
check-adapter-canary:
	@./scripts/check-adapter-canary-tests.sh

# Test the canary check itself: a comment-only file must fail it
test-check-adapter-canary:
	@./scripts/test-check-adapter-canary.sh

# Check for argument-discarding mocks in test files: Backend.Execute
# (TASK-441 L1 / GH-4708) and QualityChecker.Check (TASK-460 / GH-5062)
check-mocks:
	@./scripts/check-mocks.sh

# Check for destructive-call-gate bypasses: new ClosePullRequest/DeleteBranch/
# CreateFailureIssue/MergePullRequest call sites outside their gated helpers,
# and bare Verdict{} composite literals outside failure_class.go (TASK-459
# Phase 4 / GH-4823)
check-destructive:
	@./scripts/check-destructive-calls.sh

# Check knowledge-graph drift (graph.json vs .agent/knowledge/memories/ on disk)
check-graph:
	@python3 scripts/check-graph.py

# Run short tests (for pre-push gate)
test-short:
	go test -short -race -timeout 25m ./...

# Changed-package test gate (GH-5926). The quality gate runner exports
# PILOT_CHANGED_PACKAGES (space-separated import paths), PILOT_CHANGED_FULL (0|1)
# and PILOT_CHANGED_REASON. Full suite on any blind spot (FULL=1, or an empty list
# that is not docs-only); "no Go changes" for docs-only; otherwise only the listed
# packages. No -race here: CI keeps the full `go test -v -race ./...` as the merge gate.
# -timeout 25m as in test-short: internal/executor alone needs about 15 minutes on a
# loaded box, more than the default 10m of go test (GH-7313).
test-changed:
	@if [ "$$PILOT_CHANGED_FULL" != "1" ] && [ "$$PILOT_CHANGED_REASON" = "docs-only" ]; then \
		echo "no Go changes"; \
	elif [ "$$PILOT_CHANGED_FULL" = "1" ] || [ -z "$$PILOT_CHANGED_PACKAGES" ]; then \
		echo "test-changed: full suite ($${PILOT_CHANGED_REASON:-no scope exported})"; \
		go test -short -timeout 25m ./...; \
	else \
		echo "test-changed: $$PILOT_CHANGED_PACKAGES"; \
		go test -short -timeout 25m $$PILOT_CHANGED_PACKAGES; \
	fi

# Run integration tests (build tag separated from unit tests)
test-integration:
	go test -v -race -tags=integration ./...

# Run chaos tests for fault injection scenarios
# Tests system behavior under adverse conditions: network failures, API errors, timeouts
test-chaos:
	@echo "🔥 Running chaos tests..."
	go test -v -race -timeout 5m ./internal/chaos/...

# Run wiring tests (component initialization parity)
test-wiring:
	go test -v -count=1 -timeout 30s ./internal/wiring/...

# Run integration checks (orphan commands, build tags, etc.)
check-integration:
	@./scripts/check-integration.sh

# Test the pre-push gate's docs-only fast-path classifier (GH-4771)
test-prepush-fastpath:
	@./scripts/test-prepush-fastpath.sh

test-prepush-gate-output:
	@./scripts/test-prepush-gate-output.sh

test-install-hooks-worktree:
	@./scripts/test-install-hooks-worktree.sh

# Auto-fix common issues (formatting, imports, lint)
auto-fix:
	@./scripts/auto-fix.sh

# Pre-push validation gate - runs all checks
gate:
	@./scripts/pre-push-gate.sh

# Release - creates and pushes the version tag. CI is the sole publisher.
# Usage: make release V=0.14.6
#
# Tag-only by design: the tag push triggers .github/workflows/release.yml
# (goreleaser), which builds the binaries and publishes the GitHub release,
# the Homebrew tap, and Docker images; release-desktop.yml ships the desktop
# bundles. Do NOT create the GitHub release or upload assets here — a local
# `gh release create` races goreleaser and makes it fail with 422
# "asset already_exists", which also skips the Homebrew formula publish.
# (That broke v2.166.6's Release run; v2.166.0–166.5 shipped clean as tag-only.)
release:
ifndef V
	$(error V is required. Usage: make release V=0.14.6)
endif
	@echo "🚀 Releasing v$(V)..."
	@if [ -n "$$(git status --porcelain)" ]; then \
		echo "❌ Error: Working directory not clean. Commit or stash changes first."; \
		exit 1; \
	fi
	@if [ "$$(git branch --show-current)" != "main" ]; then \
		echo "❌ Error: Must be on main branch to release."; \
		exit 1; \
	fi
	@echo "📌 Creating and pushing git tag v$(V)..."
	git tag v$(V)
	git push origin v$(V)
	@echo "✅ Tag v$(V) pushed. CI (goreleaser) now builds binaries and publishes"
	@echo "   the GitHub release, Homebrew tap, and Docker/Desktop bundles."
	@echo "   Track it: gh run list --workflow=Release"

# Build Docker image for standalone Pilot
docker-build:
	docker build \
		--build-arg VERSION=$(VERSION) \
		--build-arg BUILD_TIME=$(BUILD_TIME) \
		-t pilot:$(VERSION) \
		.

# Push Docker image to GitHub Container Registry
docker-push:
	docker tag pilot:$(VERSION) ghcr.io/qf-studio/pilot:$(VERSION)
	docker push ghcr.io/qf-studio/pilot:$(VERSION)

# Build with embedded React dashboard at /dashboard/ (GH-1612)
build-with-dashboard: desktop-deps
	@echo "Building frontend for gateway embedding..."
	cd desktop/frontend && VITE_BASE_PATH=/dashboard/ npm run build
	@rm -rf cmd/pilot/dashboard_dist
	@cp -r desktop/frontend/dist cmd/pilot/dashboard_dist
	@echo "Building $(BINARY_NAME) with embedded dashboard..."
	go build -tags embed_dashboard $(LDFLAGS) -o bin/$(BINARY_NAME) ./cmd/pilot
	@rm -rf cmd/pilot/dashboard_dist

# Desktop app (Wails v2 + React)
desktop-deps:
	cd desktop/frontend && npm ci

desktop-dev:
	cd desktop && wails dev

desktop-build: desktop-deps
	cd desktop && wails build -platform darwin/universal -ldflags "-X main.version=$(VERSION)"

desktop: desktop-build

desktop-package: desktop-build
	@echo "Packaging Pilot.app..."
	@mkdir -p bin
	cd desktop/build/bin && COPYFILE_DISABLE=1 zip -r ../../../bin/Pilot-macOS-$(VERSION).zip Pilot.app
	@echo "Created bin/Pilot-macOS-$(VERSION).zip"

desktop-build-windows: desktop-deps
	cd desktop && wails build -platform windows/amd64 -ldflags "-X main.version=$(VERSION)"

desktop-build-linux: desktop-deps
	cd desktop && wails build -platform linux/amd64 -ldflags "-X main.version=$(VERSION)"

desktop-dmg: desktop-build
	@echo "Creating Pilot.dmg..."
	@mkdir -p bin
	@mkdir -p /tmp/pilot-dmg-staging
	@cp -R desktop/build/bin/Pilot.app /tmp/pilot-dmg-staging/
	@ln -sf /Applications /tmp/pilot-dmg-staging/Applications
	@hdiutil create -volname "Pilot" -srcfolder /tmp/pilot-dmg-staging \
		-ov -format UDZO bin/Pilot-macOS-$(VERSION).dmg
	@rm -rf /tmp/pilot-dmg-staging
	@echo "Created bin/Pilot-macOS-$(VERSION).dmg"

desktop-clean:
	rm -rf desktop/build/bin desktop/frontend/dist desktop/frontend/node_modules

# Help
help:
	@echo "Pilot Makefile Commands:"
	@echo ""
	@echo "  make build          Build the binary"
	@echo "  make build-all      Build for all platforms"
	@echo "  make run            Build and run the daemon"
	@echo "  make dev            Run in development mode"
	@echo "  make deps           Install dependencies"
	@echo "  make test           Run unit tests"
	@echo "  make test-coverage  Run tests with coverage"
	@echo "  make test-e2e       Run end-to-end tests (Go + shell)"
	@echo "  make test-e2e-go    Run Go-based E2E workflow tests"
	@echo "  make test-e2e-live  Run E2E tests with live Claude"
	@echo "  make lint           Run linter"
	@echo "  make fmt            Format code"
	@echo "  make clean          Clean build artifacts"
	@echo "  make install        Install to GOPATH/bin"
	@echo "  make install-global Install to /usr/local/bin"
	@echo "  make install-hooks  Install git pre-commit/pre-push hooks"
	@echo "  make check-secrets  Check for secret patterns in tests"
	@echo "  make check-adapter-canary  Require a canary leak test in every adapter with an HTTP client"
	@echo "  make check-mocks    Check for argument-discarding mocks (Backend.Execute, QualityChecker.Check)"
	@echo "  make check-destructive  Check for destructive-call-gate bypasses"
	@echo "  make pentest        Run the hostile-ticket pen-test harness (live backend; skipped in CI)"
	@echo "  make check-graph    Check knowledge-graph drift (graph.json vs disk)"
	@echo "  make check-integration  Check for orphan code"
	@echo "  make test-prepush-fastpath  Test the pre-push docs-only fast-path classifier"
	@echo "  make test-prepush-gate-output  Test the pre-push gate failure summary + log"
	@echo "  make test-install-hooks-worktree  Test hooks resolve the pushing worktree, installer works from a worktree"
	@echo "  make gate           Run pre-push validation gate"
	@echo "  make auto-fix       Auto-fix common issues"
	@echo "  make test-short     Run tests in short mode"
	@echo "  make test-integration Run integration tests"
	@echo "  make test-chaos     Run chaos/fault injection tests"
	@echo "  make package        Package binaries into tar.gz archives"
	@echo "  make release        Create release (V=0.x.x required)"
	@echo "  make docker-build   Build Docker image (tag: pilot:VERSION)"
	@echo "  make docker-push    Push image to ghcr.io/qf-studio/pilot"
	@echo "  make build-with-dashboard  Build with embedded React dashboard"
	@echo "  make desktop-deps          Install desktop frontend dependencies"
	@echo "  make desktop-dev           Run desktop app in dev mode"
	@echo "  make desktop-build         Build desktop app (darwin/universal)"
	@echo "  make desktop-build-windows Build desktop app (windows/amd64)"
	@echo "  make desktop-build-linux   Build desktop app (linux/amd64)"
	@echo "  make desktop-package       Package Pilot.app into zip (VERSION=vX.Y.Z)"
	@echo "  make desktop-dmg           Create Pilot.dmg installer (VERSION=vX.Y.Z)"
	@echo "  make desktop-clean         Clean desktop build artifacts"
	@echo ""
