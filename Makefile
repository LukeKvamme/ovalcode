PREFIX ?= $(HOME)/.local/bin
BINARY := oval
ALIAS  := ov

VERSION_PKG := github.com/LukeKvamme/ovalcode/internal/version
VERSION     ?= $(shell git describe --tags --match 'v*' --dirty 2>/dev/null || echo dev)
COMMIT      ?= $(shell git rev-parse HEAD 2>/dev/null || echo "")
DIRTY       ?= $(shell test -n "$$(git status --porcelain 2>/dev/null)" && echo true || echo false)
BUILD_DATE  ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS := -s -w \
	-X '$(VERSION_PKG).Version=$(VERSION)' \
	-X '$(VERSION_PKG).Commit=$(COMMIT)' \
	-X '$(VERSION_PKG).BuildDate=$(BUILD_DATE)' \
	-X '$(VERSION_PKG).Dirty=$(DIRTY)'

.PHONY: build test vet install uninstall clean deps-outdated vulncheck tag-preview tag

build:
	go build -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/oval

vet:
	go vet ./...

test:
	go test -race -count=1 ./...

install: build
	mkdir -p "$(PREFIX)"
	install -m 0755 $(BINARY) "$(PREFIX)/.oval.new"
	mv -f "$(PREFIX)/.oval.new" "$(PREFIX)/$(BINARY)"
	ln -sfn "$(BINARY)" "$(PREFIX)/$(ALIAS)"
	@echo "Installed $(PREFIX)/$(BINARY) and alias $(PREFIX)/$(ALIAS) ($(VERSION))"

uninstall:
	rm -f "$(PREFIX)/$(BINARY)" "$(PREFIX)/$(ALIAS)"

clean:
	rm -f $(BINARY) ovalcode

deps-outdated:
	@./scripts/check-deps.sh

vulncheck:
	@command -v govulncheck >/dev/null 2>&1 || { \
		echo "govulncheck not installed. Install with:"; \
		echo "  go install golang.org/x/vuln/cmd/govulncheck@latest"; \
		exit 1; \
	}
	govulncheck ./...

tag-preview:
	@./scripts/next-tag.sh --preview

tag:
	@./scripts/next-tag.sh --create
