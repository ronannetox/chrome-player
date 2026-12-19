package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Windows-1252 bytes 0x80..0x9F mapped to Unicode runes
var cp1252Extra = [32]rune{
	0x20AC, 0x0081, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021,
	0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0x008D, 0x017D, 0x008F,
	0x0090, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0x009D, 0x017E, 0x0178,
}

var (
	vttTimeRe  = regexp.MustCompile(`^((?:\d{2,}:)?\d{2}:\d{2}\.\d{3})\s*-->\s*((?:\d{2,}:)?\d{2}:\d{2}\.\d{3})(.*)$`)
	srtTimeRe  = regexp.MustCompile(`(\d{1,2}:\d{2}:\d{2}),(\d{3})\s*-->\s*(\d{1,2}:\d{2}:\d{2}),(\d{3})`)
	splitTokRe = regexp.MustCompile(`[._\s]+`)
)

func decodeSubtitleBytes(raw []byte) string {
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(raw) {
		return string(raw)
	}
	var b strings.Builder
	b.Grow(len(raw) + len(raw)/8)
	for _, c := range raw {
		if c >= 0x80 && c <= 0x9F {
			b.WriteRune(cp1252Extra[c-0x80])
		} else {
			b.WriteRune(rune(c))
		}
	}
	return b.String()
}

func srtToVtt(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = srtTimeRe.ReplaceAllString(text, "$1.$2 --> $3.$4")
	if !strings.HasPrefix(strings.TrimLeft(text, " \t\n"), "WEBVTT") {
		text = "WEBVTT\n\n" + text
	}
	return text
}

func convertSubtitleBytesToVtt(raw []byte, ext string, outVttPath string) bool {
	ext = strings.ToLower(ext)
	if !subtitleExtensions[ext] {
		ext = ".srt"
	}
	text := decodeSubtitleBytes(raw)

	if ext == ".vtt" {
		if !strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), "WEBVTT") {
			text = "WEBVTT\n\n" + text
		}
		return os.WriteFile(outVttPath, []byte(text), 0o600) == nil
	}

	if ext == ".srt" {
		return os.WriteFile(outVttPath, []byte(srtToVtt(text)), 0o600) == nil
	}

	ffmpegPath, err := lookPathCached("ffmpeg")
	if err == nil {
		tmpIn := outVttPath + ext
		if err := os.WriteFile(tmpIn, []byte(text), 0o600); err == nil {
			defer os.Remove(tmpIn)
			cmd := exec.Command(ffmpegPath, "-y", "-hide_banner", "-loglevel", "error", "-i", tmpIn, "-f", "webvtt", outVttPath)
			if cmd.Run() == nil {
				if _, stErr := os.Stat(outVttPath); stErr == nil {
					return true
				}
			}
		}
	}
	return false
}

func parseVttTs(ts string) float64 {
	parts := strings.Split(ts, ":")
	if len(parts) == 3 {
		h, _ := strconv.Atoi(parts[0])
		m, _ := strconv.Atoi(parts[1])
		s, _ := strconv.ParseFloat(parts[2], 64)
		return float64(h*3600+m*60) + s
	}
	if len(parts) == 2 {
		m, _ := strconv.Atoi(parts[0])
		s, _ := strconv.ParseFloat(parts[1], 64)
		return float64(m*60) + s
	}
	return 0
}

func fmtVttTs(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	totalMs := int64(sec*1000 + 0.5)
	ms := totalMs % 1000
	totalS := totalMs / 1000
	s := totalS % 60
	totalM := totalS / 60
	m := totalM % 60
	h := totalM / 60
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
}

func shiftVttTimestamps(vttText string, offsetSec float64) string {
	if offsetSec <= 0.001 {
		return vttText
	}
	text := strings.ReplaceAll(vttText, "\r\n", "\n")
	blocks := strings.Split(text, "\n\n")
	outBlocks := make([]string, 0, len(blocks))

	for idx, block := range blocks {
		lines := strings.Split(block, "\n")
		if idx == 0 && strings.HasPrefix(strings.TrimPrefix(lines[0], "\ufeff"), "WEBVTT") {
			outBlocks = append(outBlocks, block)
			continue
		}
		timeIdx := -1
		var match []string
		for i, line := range lines {
			if m := vttTimeRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				timeIdx = i
				match = m
				break
			}
		}
		if match == nil {
			if strings.TrimSpace(block) != "" {
				outBlocks = append(outBlocks, block)
			}
			continue
		}
		start := parseVttTs(match[1]) - offsetSec
		end := parseVttTs(match[2]) - offsetSec
		if end <= 0.001 {
			continue
		}
		if start < 0 {
			start = 0
		}
		newTime := fmt.Sprintf("%s --> %s%s", fmtVttTs(start), fmtVttTs(end), match[3])
		newLines := make([]string, 0, len(lines))
		newLines = append(newLines, lines[:timeIdx]...)
		newLines = append(newLines, newTime)
		newLines = append(newLines, lines[timeIdx+1:]...)
		outBlocks = append(outBlocks, strings.Join(newLines, "\n"))
	}
	return strings.Join(outBlocks, "\n\n") + "\n"
}

func parseExternalSubLabel(filePath, videoStem string) (label, langCode, srclang string) {
	base := filepath.Base(filePath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	suffix := ""
	if strings.HasPrefix(strings.ToLower(stem), strings.ToLower(videoStem)) {
		suffix = strings.TrimLeft(stem[len(videoStem):], "._- ")
	}

	if suffix != "" {
		lowSuffix := strings.ToLower(suffix)
		if name, ok := langNames[lowSuffix]; ok {
			langCode = lowSuffix
			label = name
		} else {
			tokens := splitTokRe.Split(suffix, -1)
			var parts []string
			for _, tok := range tokens {
				if tok == "" {
					continue
				}
				low := strings.ToLower(tok)
				if name, ok := langNames[low]; ok {
					if langCode == "" {
						langCode = low
					}
					parts = append(parts, name)
				} else {
					parts = append(parts, tok)
				}
			}
			label = strings.Join(parts, " ")
		}
	} else {
		if strings.EqualFold(stem, videoStem) {
			label = "Externa"
		} else {
			label = stem
		}
	}

	srclang = "pt"
	if len(langCode) >= 2 {
		srclang = langCode[:2]
	}
	return label, langCode, srclang
}

type discoveredSub struct {
	path  string
	isCLI bool
}

func discoverExternalSubtitles(mediaPath string, extraSubs []string) []discoveredSub {
	var found []discoveredSub
	seen := make(map[string]bool)

	addPath := func(p string, isCLI bool) {
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			real, _ = filepath.Abs(p)
		}
		if seen[real] {
			return
		}
		fi, err := os.Stat(real)
		if err != nil || fi.IsDir() {
			return
		}
		if !subtitleExtensions[strings.ToLower(filepath.Ext(real))] {
			return
		}
		seen[real] = true
		found = append(found, discoveredSub{path: real, isCLI: isCLI})
	}

	for _, p := range extraSubs {
		addPath(p, true)
	}

	mediaDir := filepath.Dir(mediaPath)
	mediaBase := filepath.Base(mediaPath)
	videoStem := strings.TrimSuffix(mediaBase, filepath.Ext(mediaBase))
	videoStemLow := strings.ToLower(videoStem)

	entries, _ := os.ReadDir(mediaDir)
	videoCount := 0
	for _, e := range entries {
		if !e.IsDir() && videoExtensions[strings.ToLower(filepath.Ext(e.Name()))] {
			videoCount++
		}
	}

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if !subtitleExtensions[ext] {
			continue
		}
		stemLow := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
		if stemLow == videoStemLow || (strings.HasPrefix(stemLow, videoStemLow) &&
			len(stemLow) > len(videoStemLow) &&
			strings.ContainsRune("._- ", rune(stemLow[len(videoStemLow)]))) {
			addPath(filepath.Join(mediaDir, name), false)
		}
	}

	for _, subDirName := range []string{"Subs", "subs", "Subtitles", "subtitles", "Legendas", "legendas"} {
		subDir := filepath.Join(mediaDir, subDirName)
		fi, err := os.Stat(subDir)
		if err != nil || !fi.IsDir() {
			continue
		}
		candidateDirs := []string{subDir}
		nested := filepath.Join(subDir, videoStem)
		if nfi, nerr := os.Stat(nested); nerr == nil && nfi.IsDir() {
			candidateDirs = []string{nested, subDir}
		}
		for _, cdir := range candidateDirs {
			subEntries, err := os.ReadDir(cdir)
			if err != nil {
				continue
			}
			for _, e := range subEntries {
				if e.IsDir() {
					continue
				}
				name := e.Name()
				ext := strings.ToLower(filepath.Ext(name))
				if !subtitleExtensions[ext] {
					continue
				}
				stemLow := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
				if cdir == nested || videoCount <= 1 || strings.HasPrefix(stemLow, videoStemLow) {
					addPath(filepath.Join(cdir, name), false)
				}
			}
		}
	}

	return found
}

func isPortugueseSub(s SubtitleTrack) bool {
	if portugueseCodes[s.Language] {
		return true
	}
	low := strings.ToLower(s.Label)
	return strings.Contains(low, "portug") || strings.Contains(low, "pt-br") || strings.Contains(low, "pt_br")
}
