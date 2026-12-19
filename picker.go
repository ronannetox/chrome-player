package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

func runPickerCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
				return cmd.Process.Kill()
			}
		}
		return nil
	}
	cmd.WaitDelay = 300 * time.Millisecond
	return cmd.Output()
}

func buildGlobList(exts map[string]bool) string {
	keys := make([]string, 0, len(exts))
	for k := range exts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	patterns := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		patterns = append(patterns, "*"+strings.ToLower(k), "*"+strings.ToUpper(k))
	}
	return strings.Join(patterns, " ")
}

func pickMediaFile(ctx context.Context, initialDir string) string {
	startDir := ""
	if initialDir != "" {
		if fi, err := os.Stat(initialDir); err == nil && fi.IsDir() {
			startDir = initialDir
		}
	}
	if startDir == "" {
		home, _ := os.UserHomeDir()
		for _, cand := range []string{
			filepath.Join(home, "Vídeos"),
			filepath.Join(home, "Videos"),
			home,
		} {
			if fi, err := os.Stat(cand); err == nil && fi.IsDir() {
				startDir = cand
				break
			}
		}
	}

	allExts := make(map[string]bool, len(videoExtensions)+len(audioExtensions)+len(imageExtensions))
	for k := range videoExtensions {
		allExts[k] = true
	}
	for k := range audioExtensions {
		allExts[k] = true
	}
	for k := range imageExtensions {
		allExts[k] = true
	}
	allGlobs := buildGlobList(allExts)
	vidGlobs := buildGlobList(videoExtensions)
	audGlobs := buildGlobList(audioExtensions)
	imgGlobs := buildGlobList(imageExtensions)

	if zenity, err := lookPathCached("zenity"); err == nil {
		args := []string{
			"--file-selection",
			"--modal",
			"--title=Abrir arquivo de mídia ou imagem",
			"--file-filter=Todos os arquivos suportados | " + allGlobs,
			"--file-filter=Vídeos | " + vidGlobs,
			"--file-filter=Áudios | " + audGlobs,
			"--file-filter=Imagens e GIFs | " + imgGlobs,
		}
		if startDir != "" {
			args = append(args, "--filename="+strings.TrimRight(startDir, "/")+"/")
		}
		out, err := runPickerCommand(ctx, zenity, args...)
		if err == nil {
			chosen := strings.TrimSpace(string(out))
			if chosen != "" {
				if fi, stErr := os.Stat(chosen); stErr == nil && !fi.IsDir() {
					abs, _ := filepath.Abs(chosen)
					return abs
				}
			}
		}
		return ""
	}

	if kdialog, err := lookPathCached("kdialog"); err == nil {
		out, err := runPickerCommand(
			ctx,
			kdialog,
			"--getopenfilename",
			startDir,
			fmt.Sprintf("Todos os suportados (%s);;Vídeos (%s);;Áudios (%s);;Imagens e GIFs (%s)", allGlobs, vidGlobs, audGlobs, imgGlobs),
			"--title", "Abrir arquivo de mídia ou imagem",
		)
		if err == nil {
			chosen := strings.TrimSpace(string(out))
			if chosen != "" {
				if fi, stErr := os.Stat(chosen); stErr == nil && !fi.IsDir() {
					abs, _ := filepath.Abs(chosen)
					return abs
				}
			}
		}
	}
	return ""
}

func pickImageFolder(ctx context.Context, initialDir string) string {
	startDir := ""
	if initialDir != "" {
		if fi, err := os.Stat(initialDir); err == nil && fi.IsDir() {
			startDir = initialDir
		}
	}
	if startDir == "" {
		home, _ := os.UserHomeDir()
		for _, cand := range []string{
			filepath.Join(home, "Imagens"),
			filepath.Join(home, "Pictures"),
			home,
		} {
			if fi, err := os.Stat(cand); err == nil && fi.IsDir() {
				startDir = cand
				break
			}
		}
	}

	if zenity, err := lookPathCached("zenity"); err == nil {
		args := []string{
			"--file-selection",
			"--directory",
			"--modal",
			"--title=Abrir pasta de imagens (Slides)",
		}
		if startDir != "" {
			args = append(args, "--filename="+strings.TrimRight(startDir, "/")+"/")
		}
		out, err := runPickerCommand(ctx, zenity, args...)
		if err == nil {
			chosen := strings.TrimSpace(string(out))
			if chosen != "" {
				if fi, stErr := os.Stat(chosen); stErr == nil && fi.IsDir() {
					abs, _ := filepath.Abs(chosen)
					return abs
				}
			}
		}
		return ""
	}

	if kdialog, err := lookPathCached("kdialog"); err == nil {
		out, err := runPickerCommand(
			ctx,
			kdialog,
			"--getexistingdirectory",
			startDir,
			"--title", "Abrir pasta de imagens (Slides)",
		)
		if err == nil {
			chosen := strings.TrimSpace(string(out))
			if chosen != "" {
				if fi, stErr := os.Stat(chosen); stErr == nil && fi.IsDir() {
					abs, _ := filepath.Abs(chosen)
					return abs
				}
			}
		}
	}
	return ""
}

func pickSubtitleFile(ctx context.Context, initialDir string) (string, bool) {
	startDir := ""
	if initialDir != "" {
		if fi, err := os.Stat(initialDir); err == nil && fi.IsDir() {
			startDir = initialDir
		}
	}
	if startDir == "" {
		home, _ := os.UserHomeDir()
		startDir = home
	}

	subGlobs := buildGlobList(subtitleExtensions)

	if zenity, err := lookPathCached("zenity"); err == nil {
		args := []string{
			"--file-selection",
			"--modal",
			"--title=Carregar arquivo de legenda",
			"--file-filter=Legendas | " + subGlobs,
		}
		if startDir != "" {
			args = append(args, "--filename="+strings.TrimRight(startDir, "/")+"/")
		}
		out, err := runPickerCommand(ctx, zenity, args...)
		if err == nil {
			chosen := strings.TrimSpace(string(out))
			if chosen != "" {
				if fi, stErr := os.Stat(chosen); stErr == nil && !fi.IsDir() {
					abs, _ := filepath.Abs(chosen)
					return abs, true
				}
			}
		}
		return "", true
	}

	if kdialog, err := lookPathCached("kdialog"); err == nil {
		out, err := runPickerCommand(
			ctx,
			kdialog,
			"--getopenfilename",
			startDir,
			fmt.Sprintf("Legendas (%s)", subGlobs),
			"--title", "Carregar arquivo de legenda",
		)
		if err == nil {
			chosen := strings.TrimSpace(string(out))
			if chosen != "" {
				if fi, stErr := os.Stat(chosen); stErr == nil && !fi.IsDir() {
					abs, _ := filepath.Abs(chosen)
					return abs, true
				}
			}
		}
		return "", true
	}

	return "", false
}
