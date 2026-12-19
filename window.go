package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultWindowWidth  = 1024
	defaultWindowHeight = 768
)

// WindowConfig defines the initial window dimensions and placement behavior.
// This is the single source of truth shared across standalone mode, daemon mode,
// Chrome launch flags, and the frontend player page.
type WindowConfig struct {
	Width  int  `json:"width"`
	Height int  `json:"height"`
	Center bool `json:"center"`
}

// DefaultWindowConfig holds the default initial window geometry.
var DefaultWindowConfig = WindowConfig{
	Width:  defaultWindowWidth,
	Height: defaultWindowHeight,
	Center: true,
}

func (c WindowConfig) normalized() WindowConfig {
	if c.Width <= 0 {
		c.Width = defaultWindowWidth
	}
	if c.Height <= 0 {
		c.Height = defaultWindowHeight
	}
	return c
}

// ScreenRect represents the geometry of a display monitor in logical pixels (DIPs).
type ScreenRect struct {
	X      int
	Y      int
	Width  int
	Height int
}

// WindowBounds represents the concrete initial window size and optional screen position.
type WindowBounds struct {
	Width       int
	Height      int
	X           int
	Y           int
	HasPosition bool
}

// computeWindowBounds calculates concrete window dimensions and centered coordinates
// for the given screen rectangle. If screen is nil or invalid, dimensions are returned
// without an explicit position.
func computeWindowBounds(cfg WindowConfig, screen *ScreenRect) WindowBounds {
	cfg = cfg.normalized()
	bounds := WindowBounds{
		Width:  cfg.Width,
		Height: cfg.Height,
	}
	if screen == nil || screen.Width <= 0 || screen.Height <= 0 {
		return bounds
	}
	if bounds.Width > screen.Width {
		bounds.Width = screen.Width
	}
	if bounds.Height > screen.Height {
		bounds.Height = screen.Height
	}
	if cfg.Center {
		bounds.X = screen.X + (screen.Width-bounds.Width)/2
		bounds.Y = screen.Y + (screen.Height-bounds.Height)/2
		bounds.HasPosition = true
	}
	return bounds
}

// resolveWindowBounds computes the initial window bounds against the detected primary display.
func resolveWindowBounds(cfg WindowConfig) WindowBounds {
	return computeWindowBounds(cfg, detectPrimaryScreen())
}

// chromeWindowArgs builds the Chrome CLI flags for initial window size and position.
func chromeWindowArgs(bounds WindowBounds) []string {
	w := bounds.Width
	h := bounds.Height
	if w <= 0 {
		w = defaultWindowWidth
	}
	if h <= 0 {
		h = defaultWindowHeight
	}
	args := []string{fmt.Sprintf("--window-size=%d,%d", w, h)}
	if bounds.HasPosition {
		args = append(args, fmt.Sprintf("--window-position=%d,%d", bounds.X, bounds.Y))
	}
	return args
}

var (
	xrandrConnectedRe = regexp.MustCompile(`\bconnected\b.*?\b(\d+)x(\d+)([+-]\d+)([+-]\d+)\b`)
	xrandrCurrentRe   = regexp.MustCompile(`\bcurrent\s+(\d+)\s*x\s*(\d+)\b`)
)

// parseXrandrPrimaryScreen extracts the primary connected monitor geometry (or the
// first active connected monitor, falling back to the X screen size) from `xrandr --query`.
func parseXrandrPrimaryScreen(output string) *ScreenRect {
	var fallback *ScreenRect
	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, " connected") {
			continue
		}
		m := xrandrConnectedRe.FindStringSubmatch(line)
		if len(m) != 5 {
			continue
		}
		w, errW := strconv.Atoi(m[1])
		h, errH := strconv.Atoi(m[2])
		x, errX := strconv.Atoi(m[3])
		y, errY := strconv.Atoi(m[4])
		if errW != nil || errH != nil || errX != nil || errY != nil || w <= 0 || h <= 0 {
			continue
		}
		rect := &ScreenRect{X: x, Y: y, Width: w, Height: h}
		if strings.Contains(line, " connected primary ") {
			return rect
		}
		if fallback == nil {
			fallback = rect
		}
	}
	if fallback != nil {
		return fallback
	}
	if m := xrandrCurrentRe.FindStringSubmatch(output); len(m) == 3 {
		w, errW := strconv.Atoi(m[1])
		h, errH := strconv.Atoi(m[2])
		if errW == nil && errH == nil && w > 0 && h > 0 {
			return &ScreenRect{Width: w, Height: h}
		}
	}
	return nil
}

// parseXftScale extracts the X11 DPI scale factor (Xft.dpi / 96) from `xrdb -query`.
func parseXftScale(output string) float64 {
	for _, line := range strings.Split(output, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(k) != "Xft.dpi" {
			continue
		}
		dpi, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err == nil && dpi > 96 {
			return dpi / 96.0
		}
	}
	return 1.0
}

func scaleScreenRect(rect *ScreenRect, scale float64) *ScreenRect {
	if rect == nil || scale <= 1.0 {
		return rect
	}
	sw := int(math.Round(float64(rect.Width) / scale))
	sh := int(math.Round(float64(rect.Height) / scale))
	if sw <= 0 || sh <= 0 {
		return rect
	}
	return &ScreenRect{
		X:      int(math.Round(float64(rect.X) / scale)),
		Y:      int(math.Round(float64(rect.Y) / scale)),
		Width:  sw,
		Height: sh,
	}
}

func detectPrimaryScreen() *ScreenRect {
	if strings.TrimSpace(os.Getenv("DISPLAY")) == "" {
		return nil
	}
	xrandrPath, err := lookPathCached("xrandr")
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, xrandrPath, "--query").Output()
	if err != nil {
		return nil
	}
	rect := parseXrandrPrimaryScreen(string(out))
	if rect == nil {
		return nil
	}
	if xrdbPath, err := lookPathCached("xrdb"); err == nil {
		if dpiOut, err := exec.CommandContext(ctx, xrdbPath, "-query").Output(); err == nil {
			rect = scaleScreenRect(rect, parseXftScale(string(dpiOut)))
		}
	}
	return rect
}

// prepareChromeWindowPrefs updates Chrome's profile Preferences atomically in a single pass:
//   - removes any persisted window placement keys so Chrome does not restore stale or maximized bounds
//   - enforces the native system title bar (browser.custom_chrome_frame = false)
func prepareChromeWindowPrefs(profileDir string) {
	prefsPath := filepath.Join(profileDir, "Default", "Preferences")
	data := map[string]any{}
	fileExists := false

	raw, err := os.ReadFile(prefsPath)
	if err == nil {
		fileExists = true
		if json.Unmarshal(raw, &data) != nil {
			return
		}
	} else if !os.IsNotExist(err) {
		return
	}

	browser, ok := data["browser"].(map[string]any)
	if !ok {
		browser = map[string]any{}
		data["browser"] = browser
	}

	changed := !fileExists
	for k := range browser {
		if strings.Contains(k, "window_placement") {
			delete(browser, k)
			changed = true
		}
	}
	if v, ok := browser["custom_chrome_frame"].(bool); !ok || v {
		browser["custom_chrome_frame"] = false
		changed = true
	}

	if !changed {
		return
	}

	encoded, err := json.Marshal(data)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(prefsPath), 0o755); err != nil {
		return
	}
	tmpPath := fmt.Sprintf("%s.tmp.%d", prefsPath, os.Getpid())
	if os.WriteFile(tmpPath, encoded, 0o600) == nil {
		_ = os.Rename(tmpPath, prefsPath)
	}
}
