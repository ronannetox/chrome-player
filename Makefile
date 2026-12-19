BINARY = chrome-player
PREFIX_BIN = $(HOME)/.local/bin
PREFIX_APPS = $(HOME)/.local/share/applications
PREFIX_ICONS = $(HOME)/.local/share/icons/hicolor/scalable/apps
PREFIX_SYSTEMD = $(HOME)/.config/systemd/user

.PHONY: build install uninstall test clean

build:
	go build -ldflags="-s -w" -o $(BINARY) .

install: build
	install -Dm755 $(BINARY) $(PREFIX_BIN)/$(BINARY)
	install -Dm644 assets/chrome-player.desktop $(PREFIX_APPS)/chrome-player.desktop
	install -Dm644 assets/chrome-player.svg $(PREFIX_ICONS)/chrome-player.svg
	install -Dm644 assets/chrome-player.service $(PREFIX_SYSTEMD)/chrome-player.service
	@if command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then \
		systemctl --user daemon-reload; \
		systemctl --user try-restart chrome-player.service || true; \
	fi

uninstall:
	@if command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then \
		systemctl --user disable --now chrome-player.service 2>/dev/null || true; \
	fi
	rm -f $(PREFIX_BIN)/$(BINARY)
	rm -f $(PREFIX_APPS)/chrome-player.desktop
	rm -f $(PREFIX_ICONS)/chrome-player.svg
	rm -f $(PREFIX_SYSTEMD)/chrome-player.service
	@if command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then \
		systemctl --user daemon-reload || true; \
	fi

test:
	go test -v ./...

clean:
	rm -f $(BINARY)
