# doge build helpers. Stamps the version and current git hash into the
# binary so `doge --version` reports which commit it was built from, e.g.
# "0.4.0 (10f8bca)" or "0.4.0 (10f8bca-dirty)" for a dirty working tree.
#
# Mesh: the P2P layer is compiled in only with `-tags mesh` (default builds
# stay libp2p-free). Use the build-mesh* targets for mesh-enabled binaries.
VERSION   ?= 0.12.0
GIT_HASH  := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
GIT_DIRTY := $(shell git status --porcelain 2>/dev/null | grep -q . && echo -dirty || echo "")
LDFLAGS   := -s -w -X 'main.version=$(VERSION)' -X 'main.gitCommit=$(GIT_HASH)$(GIT_DIRTY)'

# 根 module 是库：lib/ 抽离集（未来独立仓库）+ components/ doge 侧可选件 + harness/ 电池；
# app/ 是嵌套 module（应用），desktop/examples 亦为嵌套 module。
.PHONY: build build-mesh build-linux build-mesh-linux build-darwin desktop desktop-mesh desktop-app test test-race test-mesh vet guard tidy examples clean

build: ## build for the current platform
	cd app && go build -trimpath -o ../dist/doge -ldflags "$(LDFLAGS)" ./cmd/doge

build-mesh: ## build with P2P mesh support (-tags mesh)
	cd app && go build -trimpath -tags mesh -o ../dist/doge-mesh -ldflags "$(LDFLAGS)" ./cmd/doge

build-linux: ## cross-compile for linux/amd64
	cd app && GOOS=linux GOARCH=amd64 go build -trimpath -o ../dist/doge-linux-amd64 -ldflags "$(LDFLAGS)" ./cmd/doge

build-mesh-linux: ## cross-compile mesh-enabled binary for linux/amd64
	cd app && GOOS=linux GOARCH=amd64 go build -trimpath -tags mesh -o ../dist/doge-mesh-linux-amd64 -ldflags "$(LDFLAGS)" ./cmd/doge

build-darwin: ## cross-compile for darwin/amd64
	cd app && GOOS=darwin GOARCH=amd64 go build -trimpath -o ../dist/doge-darwin-amd64 -ldflags "$(LDFLAGS)" ./cmd/doge

# Desktop client (wails v3, separate module in app/desktop/). CGO is required
# on macOS: the window links Cocoa/WebKit.
desktop: ## build the desktop client (mesh compiled in, runtime switchable)
	cd app/desktop && CGO_ENABLED=1 go build -trimpath -tags mesh -o ../../dist/doge-desktop -ldflags "$(LDFLAGS)" .

desktop-mesh: ## alias of desktop (mesh is compiled in and switchable at runtime)
	cd app/desktop && CGO_ENABLED=1 go build -trimpath -tags mesh -o ../../dist/doge-desktop-mesh -ldflags "$(LDFLAGS)" .

desktop-app: ## package dist/doge-desktop as a macOS .app (requires the wails3 CLI)
	@command -v wails3 >/dev/null 2>&1 || { \
		echo "wails3 CLI not found. Install it with:"; \
		echo "  go install github.com/wailsapp/wails/v3/cmd/wails3@latest"; \
		exit 1; }
	cd app/desktop && wails3 package -b ../../dist/doge-desktop

test: ## run the library and app test suites
	go test ./...
	cd mcp && go test ./...
	cd app && go test ./...

test-race: ## full regression with -race (library + app)
	go test -race ./...
	cd mcp && go test -race ./...
	cd app && go test -race ./...

vet: guard ## go vet for the library and app (guard first)
	go vet ./...
	cd mcp && go vet ./...
	cd app && go vet ./...

guard: ## 抽离不变量：lib/ 自封闭、loop 依赖白名单、doge 侧不 import app
	@echo "==> guard: lib/ 子树自封闭"
	@bad=$$(go list -f '{{range .Imports}}{{println .}}{{end}}{{range .TestImports}}{{println .}}{{end}}{{range .XTestImports}}{{println .}}{{end}}' ./lib/... | \
		grep -E '^github\.com/Cheivin/doge-agent/(harness|components|internal|app)(/|$$)' || true); \
	if [ -n "$$bad" ]; then echo "lib/ 越界 import:"; echo "$$bad"; exit 1; fi
	@echo "==> guard: loop 依赖白名单（标准库 / lib/loop / lib/logging / jsonschema）"
	@bad=$$(go list -f '{{range .Imports}}{{println .}}{{end}}' ./lib/loop/... | \
		grep '\.' | \
		grep -Ev '^(github\.com/Cheivin/doge-agent/lib/loop(/|$$)|github\.com/Cheivin/doge-agent/lib/logging$$|github\.com/santhosh-tekuri/jsonschema/v6$$)' || true); \
	if [ -n "$$bad" ]; then echo "loop 越界依赖:"; echo "$$bad"; exit 1; fi
	@echo "==> guard: doge 侧不 import app"
	@bad=$$(grep -rn --include='*.go' '"github\.com/Cheivin/doge-agent/app' lib harness components mcp || true); \
	if [ -n "$$bad" ]; then echo "越界 import app:"; echo "$$bad"; exit 1; fi
	@echo "==> guard: mcp/ 不 import harness/components/app"
	@bad=$$((cd mcp && go list -f '{{range .Imports}}{{println .}}{{end}}{{range .TestImports}}{{println .}}{{end}}{{range .XTestImports}}{{println .}}{{end}}' ./...) | \
		grep -E '^github\.com/Cheivin/doge-agent/(harness|components|app)(/|$$)' || true); \
	if [ -n "$$bad" ]; then echo "mcp 越界 import:"; echo "$$bad"; exit 1; fi
	@echo "guard OK"

test-mesh: ## run the mesh test suite (-tags mesh)
	cd app && go test -tags mesh ./internal/mesh/...

tidy: ## go mod tidy for every module
	go mod tidy
	cd mcp && go mod tidy
	cd app && go mod tidy
	cd app/desktop && go mod tidy
	cd examples && go mod tidy

examples: ## run the composition examples (offline, public API only)
	cd examples && go run ./loop-only && go run ./loop-builtin && go run ./loop-mcp && go run ./loop-skills && go run ./full

clean:
	rm -f doge doge-mesh doge-linux-amd64 doge-mesh-linux-amd64
	rm -f dist/doge dist/doge-mesh dist/doge-linux-amd64 dist/doge-mesh-linux-amd64
	rm -f dist/doge-darwin-amd64 dist/doge-desktop dist/doge-desktop-mesh
