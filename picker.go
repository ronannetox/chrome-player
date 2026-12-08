package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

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

func pickMediaFile(initialDir string) string {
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

	allExts := make(map[string]bool, len(videoExtensions)+len(audioExtensions))
	for k := range videoExtensions {
		allExts[k] = true
	}
	for k := range audioExtensions {
		allExts[k] = true
	}
	allGlobs := buildGlobList(allExts)
	vidGlobs := buildGlobList(videoExtensions)
	audGlobs := buildGlobList(audioExtensions)

	if zenity, err := exec.LookPath("zenity"); err == nil {
		args := []string{
			"--file-selection",
			"--title=Abrir arquivo de vídeo ou áudio",
			"--file-filter=Vídeos e Áudios | " + allGlobs,
			"--file-filter=Apenas Vídeos | " + vidGlobs,
			"--file-filter=Apenas Áudios | " + audGlobs,
		}
		if startDir != "" {
			args = append(args, "--filename="+strings.TrimRight(startDir, "/")+"/")
		}
		out, err := exec.Command(zenity, args...).Output()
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

	if kdialog, err := exec.LookPath("kdialog"); err == nil {
		out, err := exec.Command(
			kdialog,
			"--getopenfilename",
			startDir,
			fmt.Sprintf("Vídeos e Áudios (%s);;Vídeos (%s);;Áudios (%s)", allGlobs, vidGlobs, audGlobs),
			"--title", "Abrir arquivo de vídeo ou áudio",
		).Output()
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

func pickSubtitleFile(initialDir string) (string, bool) {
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

	if zenity, err := exec.LookPath("zenity"); err == nil {
		args := []string{
			"--file-selection",
			"--title=Carregar arquivo de legenda",
			"--file-filter=Legendas | " + subGlobs,
		}
		if startDir != "" {
			args = append(args, "--filename="+strings.TrimRight(startDir, "/")+"/")
		}
		out, err := exec.Command(zenity, args...).Output()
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

	if kdialog, err := exec.LookPath("kdialog"); err == nil {
		out, err := exec.Command(
			kdialog,
			"--getopenfilename",
			startDir,
			fmt.Sprintf("Legendas (%s)", subGlobs),
			"--title", "Carregar arquivo de legenda",
		).Output()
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
