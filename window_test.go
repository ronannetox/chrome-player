package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestComputeWindowBounds(t *testing.T) {
	t.Run("centered on 1080p screen", func(t *testing.T) {
		got := computeWindowBounds(DefaultWindowConfig, &ScreenRect{X: 0, Y: 0, Width: 1920, Height: 1080})
		want := WindowBounds{Width: 1024, Height: 768, X: 448, Y: 156, HasPosition: true}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("centered on offset primary monitor", func(t *testing.T) {
		got := computeWindowBounds(DefaultWindowConfig, &ScreenRect{X: 1920, Y: 100, Width: 2560, Height: 1440})
		want := WindowBounds{Width: 1024, Height: 768, X: 2688, Y: 436, HasPosition: true}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("clamped when screen is smaller than default window", func(t *testing.T) {
		got := computeWindowBounds(DefaultWindowConfig, &ScreenRect{X: 0, Y: 0, Width: 800, Height: 600})
		want := WindowBounds{Width: 800, Height: 600, X: 0, Y: 0, HasPosition: true}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("nil screen omits position", func(t *testing.T) {
		got := computeWindowBounds(DefaultWindowConfig, nil)
		want := WindowBounds{Width: 1024, Height: 768, HasPosition: false}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("center disabled omits position", func(t *testing.T) {
		got := computeWindowBounds(WindowConfig{Width: 1280, Height: 720, Center: false}, &ScreenRect{Width: 1920, Height: 1080})
		want := WindowBounds{Width: 1280, Height: 720, HasPosition: false}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("zero dimensions fall back to defaults", func(t *testing.T) {
		got := computeWindowBounds(WindowConfig{Center: true}, &ScreenRect{Width: 1920, Height: 1080})
		want := WindowBounds{Width: defaultWindowWidth, Height: defaultWindowHeight, X: 448, Y: 156, HasPosition: true}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
}

func TestChromeWindowArgs(t *testing.T) {
	withPos := chromeWindowArgs(WindowBounds{Width: 1024, Height: 768, X: 448, Y: 156, HasPosition: true})
	wantWithPos := []string{"--window-size=1024,768", "--window-position=448,156"}
	if !reflect.DeepEqual(withPos, wantWithPos) {
		t.Fatalf("got %v, want %v", withPos, wantWithPos)
	}

	noPos := chromeWindowArgs(WindowBounds{Width: 1024, Height: 768})
	wantNoPos := []string{"--window-size=1024,768"}
	if !reflect.DeepEqual(noPos, wantNoPos) {
		t.Fatalf("got %v, want %v", noPos, wantNoPos)
	}
}

func TestParseXrandrPrimaryScreen(t *testing.T) {
	multi := strings.Join([]string{
		"Screen 0: minimum 320 x 200, current 4480 x 1440, maximum 16384 x 16384",
		"DP-1 connected 1920x1080+0+0 (normal left inverted right x axis y axis) 527mm x 296mm",
		"HDMI-1 connected primary 2560x1440+1920+0 (normal left inverted right x axis y axis) 597mm x 336mm",
	}, "\n")
	if got := parseXrandrPrimaryScreen(multi); got == nil || *got != (ScreenRect{X: 1920, Y: 0, Width: 2560, Height: 1440}) {
		t.Fatalf("multi-monitor primary mismatch: got %+v", got)
	}

	noPrimary := strings.Join([]string{
		"Screen 0: minimum 16 x 16, current 1366 x 768, maximum 32767 x 32767",
		"HDMI-1 connected (normal left inverted right x axis y axis)",
		"eDP-1 connected 1366x768+0+0 (normal left inverted right x axis y axis) 344mm x 194mm",
	}, "\n")
	if got := parseXrandrPrimaryScreen(noPrimary); got == nil || *got != (ScreenRect{X: 0, Y: 0, Width: 1366, Height: 768}) {
		t.Fatalf("fallback connected monitor mismatch: got %+v", got)
	}

	screenOnly := "Screen 0: minimum 16 x 16, current 1920 x 1080, maximum 32767 x 32767\n"
	if got := parseXrandrPrimaryScreen(screenOnly); got == nil || *got != (ScreenRect{X: 0, Y: 0, Width: 1920, Height: 1080}) {
		t.Fatalf("screen current fallback mismatch: got %+v", got)
	}

	if got := parseXrandrPrimaryScreen("not valid xrandr output"); got != nil {
		t.Fatalf("expected nil for invalid output, got %+v", got)
	}
}

func TestParseXftScaleAndScaleScreenRect(t *testing.T) {
	if s := parseXftScale("Xft.dpi:\t192\n*customization:\t-color\n"); s != 2.0 {
		t.Fatalf("expected scale 2.0, got %v", s)
	}
	if s := parseXftScale("Xft.dpi:\t96\n"); s != 1.0 {
		t.Fatalf("expected scale 1.0, got %v", s)
	}
	if s := parseXftScale(""); s != 1.0 {
		t.Fatalf("expected default scale 1.0, got %v", s)
	}

	scaled := scaleScreenRect(&ScreenRect{X: 0, Y: 0, Width: 3840, Height: 2160}, 2.0)
	if scaled == nil || *scaled != (ScreenRect{X: 0, Y: 0, Width: 1920, Height: 1080}) {
		t.Fatalf("unexpected scaled rect: %+v", scaled)
	}
}

func TestPrepareChromeWindowPrefs(t *testing.T) {
	// Missing Preferences -> creates it with custom_chrome_frame=false
	profNew := t.TempDir()
	prepareChromeWindowPrefs(profNew)
	prefsNew := filepath.Join(profNew, "Default", "Preferences")
	raw, err := os.ReadFile(prefsNew)
	if err != nil {
		t.Fatalf("read new prefs: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal new prefs: %v", err)
	}
	browser, ok := parsed["browser"].(map[string]any)
	if !ok || browser["custom_chrome_frame"] != false {
		t.Fatalf("expected browser.custom_chrome_frame=false, got: %s", raw)
	}

	// Idempotency: second call on already-clean prefs should not rewrite file
	past := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	_ = os.Chtimes(prefsNew, past, past)
	prepareChromeWindowPrefs(profNew)
	if fi, err := os.Stat(prefsNew); err != nil || !fi.ModTime().Equal(past) {
		t.Fatalf("expected already-clean prefs not to be rewritten")
	}

	// Existing Preferences -> strips all *window_placement* keys, sets custom_chrome_frame=false, preserves unrelated keys
	profExisting := t.TempDir()
	defDir := filepath.Join(profExisting, "Default")
	if err := os.MkdirAll(defDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	prefs := filepath.Join(defDir, "Preferences")
	initial := `{"browser":{"custom_chrome_frame":true,"window_placement":{"top":0},"app_window_placement":{"127":{"0":{"0":{"1_/":{"maximized":true}}}}},"other":"keep"}}`
	if err := os.WriteFile(prefs, []byte(initial), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	prepareChromeWindowPrefs(profExisting)
	after, err := os.ReadFile(prefs)
	if err != nil {
		t.Fatalf("read existing prefs: %v", err)
	}
	s := string(after)
	if strings.Contains(s, "window_placement") {
		t.Fatalf("expected all window_placement keys removed, got: %s", s)
	}
	if !strings.Contains(s, `"custom_chrome_frame":false`) || !strings.Contains(s, `"other":"keep"`) {
		t.Fatalf("unexpected prefs after update: %s", s)
	}
}
