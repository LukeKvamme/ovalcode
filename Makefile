PREFIX ?= $(HOME)/.local/bin
BINARY := oval
ALIAS  := ov

.PHONY: build test vet install uninstall clean

build:
	go build -o $(BINARY) ./cmd/oval

vet:
	go vet ./...

test:
	go test -race -count=1 ./...

install: build
	mkdir -p "$(PREFIX)"
	install -m 0755 $(BINARY) "$(PREFIX)/$(BINARY)"
	ln -sf "$(BINARY)" "$(PREFIX)/$(ALIAS)"
	@echo "Installed $(PREFIX)/$(BINARY) and alias $(PREFIX)/$(ALIAS)"

uninstall:
	rm -f "$(PREFIX)/$(BINARY)" "$(PREFIX)/$(ALIAS)"

clean:
	rm -f $(BINARY) ovalcode
