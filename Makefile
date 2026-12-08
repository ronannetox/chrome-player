BINARY = chrome-player
PREFIX_BIN = $(HOME)/.local/bin
PREFIX_APPS = $(HOME)/.local/share/applications
PREFIX_ICONS = $(HOME)/.local/share/icons/hicolor/scalable/apps

.PHONY: build install test clean

build:
	go build -ldflags="-s -w" -o $(BINARY) .

install: build
	install -Dm755 $(BINARY) $(PREFIX_BIN)/$(BINARY)
	install -Dm644 assets/chrome-player.desktop $(PREFIX_APPS)/chrome-player.desktop
	install -Dm644 assets/chrome-player.svg $(PREFIX_ICONS)/chrome-player.svg

test:
	go test -v ./...

clean:
	rm -f $(BINARY)
