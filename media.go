package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

func isDeviceAccessible(path string) bool {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func findVaapiDevice() string {
	preferred := "/dev/dri/renderD128"
	if isDeviceAccessible(preferred) {
		return preferred
	}
	entries, err := os.ReadDir("/dev/dri")
	if err != nil {
		return ""
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "renderD") {
			p := filepath.Join("/dev/dri", e.Name())
			if isDeviceAccessible(p) {
				return p
			}
		}
	}
	return ""
}

func detectVaapiEncoder(store *StateStore) (string, bool) {
	if store != nil {
		ps := store.Load()
		if ps.Global.VaapiChecked {
			if ps.Global.VaapiDevice == "" {
				return "", false
			}
			if isDeviceAccessible(ps.Global.VaapiDevice) {
				return ps.Global.VaapiDevice, ps.Global.VaapiLowPower
			}
		}
	}

	ffmpegPath, err := lookPathCached("ffmpeg")
	if err != nil {
		return "", false
	}
	dev := findVaapiDevice()
	if dev == "" {
		if store != nil {
			store.SaveVaapiCache("", false)
		}
		return "", false
	}

	for _, lowPower := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		args := []string{
			"-hide_banner", "-loglevel", "error",
			"-init_hw_device", "vaapi=va:" + dev,
			"-filter_hw_device", "va",
			"-f", "lavfi", "-i", "color=c=black:s=64x64:d=0.04:r=25",
			"-vf", "format=nv12,hwupload",
			"-c:v", "h264_vaapi",
		}
		if lowPower {
			args = append(args, "-low_power", "1")
		}
		args = append(args, "-frames:v", "1", "-f", "null", "-")
		cmd := exec.CommandContext(ctx, ffmpegPath, args...)
		runErr := cmd.Run()
		cancel()
		if runErr == nil {
			if store != nil {
				store.SaveVaapiCache(dev, lowPower)
			}
			return dev, lowPower
		}
	}

	if store != nil {
		store.SaveVaapiCache("", false)
	}
	return "", false
}

type AudioTrack struct {
	Index          int    `json:"index"`
	Codec          string `json:"codec"`
	Channels       int    `json:"channels"`
	Language       string `json:"language"`
	Label          string `json:"label"`
	ShortLabel     string `json:"shortLabel"`
	Meta           string `json:"meta"`
	IsDefault      bool   `json:"isDefault"`
	NativePlayable bool   `json:"nativePlayable"`
}

type SubtitleTrack struct {
	ID        int    `json:"id"`
	Key       string `json:"key,omitempty"`
	Source    string `json:"source"`
	SubIndex  int    `json:"subIndex,omitempty"`
	Codec     string `json:"codec,omitempty"`
	Language  string `json:"language"`
	SrcLang   string `json:"srclang"`
	Label     string `json:"label"`
	Meta      string `json:"meta"`
	IsDefault bool   `json:"isDefault"`
	IsForced  bool   `json:"isForced"`
	Supported bool   `json:"supported"`
	URL       string `json:"url"`
}

type ImageItem struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
	IsGif bool   `json:"isGif,omitempty"`
	URL   string `json:"url"`
}

type FrontendConfig struct {
	HasMedia          bool            `json:"hasMedia"`
	MediaKind         string          `json:"mediaKind"`
	Title             string          `json:"title"`
	IsAudio           bool            `json:"isAudio"`
	TranscodeMode     bool            `json:"transcodeMode"`
	TranscodeBadge    string          `json:"transcodeBadge"`
	Duration          float64         `json:"duration"`
	ResumePosition    float64         `json:"resumePosition"`
	SavedVolume       float64         `json:"savedVolume"`
	SavedMuted        bool            `json:"savedMuted"`
	AudioTracks       []AudioTrack    `json:"audioTracks"`
	NativeAudioIdx    *int            `json:"nativeAudioIdx"`
	InitialAudioIdx   *int            `json:"initialAudioIdx"`
	SubtitleTracks    []SubtitleTrack `json:"subtitleTracks"`
	InitialSubID      *int            `json:"initialSubId"`
	PreferredSubID    *int            `json:"preferredSubId"`
	Keyframes         []float64       `json:"keyframes,omitempty"`
	Images            []ImageItem     `json:"images,omitempty"`
	InitialImageIdx   int             `json:"initialImageIdx,omitempty"`
	FolderName        string          `json:"folderName,omitempty"`
	AutoSlideshow     bool            `json:"autoSlideshow,omitempty"`
	SlideshowInterval int             `json:"slideshowInterval,omitempty"`
	DaemonMode        bool            `json:"daemonMode,omitempty"`
	Window            WindowConfig    `json:"window"`
}

type ffprobeOutput struct {
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
	Streams []struct {
		CodecType   string            `json:"codec_type"`
		CodecName   string            `json:"codec_name"`
		PixFmt      string            `json:"pix_fmt"`
		Channels    int               `json:"channels"`
		Duration    string            `json:"duration"`
		Tags        map[string]string `json:"tags"`
		Disposition map[string]int    `json:"disposition"`
	} `json:"streams"`
}

type activeStreamKey struct {
	kind string
	sid  int
}

type MediaState struct {
	mediaPath     string
	fileKey       string
	mediaMime     string
	mediaKind     string
	ext           string
	isAudio       bool
	workDir       string
	stateStore    *StateStore
	resumeEnabled bool

	imagePaths    []string
	images        []ImageItem
	initialImgIdx int
	folderName    string
	autoSlideshow bool

	duration       float64
	hasVideo       bool
	videoStreamIdx int
	videoCodec     string
	videoPixFmt    string
	keyframes      []float64

	transcodeMu    sync.RWMutex
	transcodeMode  bool
	canCopyVideo   bool
	vaapiDevice    string
	vaapiLowPower  bool
	useVaapiHwdec  bool
	transcodeBadge string

	savedVolume    float64
	savedMuted     bool
	resumePosition float64
	savedFileEntry *FileEntry

	audioTracks     []AudioTrack
	nativeAudioIdx  *int
	initialAudioIdx *int

	subMu          sync.Mutex
	subtitleTracks []SubtitleTrack
	subtitleFiles  map[int]string
	initialSubID   *int
	preferredSubID *int

	frameMu    sync.Mutex
	frameCache map[int64]cachedPreviewFrame
	frameOrder []int64

	scrubberMu    sync.Mutex
	scrubber      *nativeScrubber
	scrubberTried bool
	nextSubID      int
	embeddedReady  chan struct{}

	procMu        sync.Mutex
	streamCancels map[activeStreamKey]map[int]context.CancelFunc
	allCancels    map[int]context.CancelFunc
	cancelSeq     int
	closed        bool
	bgWg          sync.WaitGroup
}

func mimeForPath(p string) string {
	ext := strings.ToLower(filepath.Ext(p))
	if m := mimeOverrides[ext]; m != "" {
		return m
	}
	if m := mime.TypeByExtension(ext); m != "" {
		return m
	}
	return "application/octet-stream"
}

func naturalLess(a, b string) bool {
	ra := []rune(a)
	rb := []rune(b)
	ia, ib := 0, 0
	for ia < len(ra) && ib < len(rb) {
		da := unicode.IsDigit(ra[ia])
		db := unicode.IsDigit(rb[ib])
		if da && db {
			za := ia
			for za < len(ra) && ra[za] == '0' {
				za++
			}
			ea := za
			for ea < len(ra) && unicode.IsDigit(ra[ea]) {
				ea++
			}

			zb := ib
			for zb < len(rb) && rb[zb] == '0' {
				zb++
			}
			eb := zb
			for eb < len(rb) && unicode.IsDigit(rb[eb]) {
				eb++
			}

			la, lb := ea-za, eb-zb
			if la != lb {
				return la < lb
			}
			for k := 0; k < la; k++ {
				if ra[za+k] != rb[zb+k] {
					return ra[za+k] < rb[zb+k]
				}
			}
			// Same numeric value: fewer leading zeros first
			if (za - ia) != (zb - ib) {
				return (za - ia) < (zb - ib)
			}
			ia, ib = ea, eb
			continue
		}
		la := unicode.ToLower(ra[ia])
		lb := unicode.ToLower(rb[ib])
		if la != lb {
			return la < lb
		}
		ia++
		ib++
	}
	if len(ra) != len(rb) {
		return len(ra) < len(rb)
	}
	return a < b
}

func hasAnyImageInDir(dirPath string) bool {
	f, err := os.Open(dirPath)
	if err != nil {
		return false
	}
	defer f.Close()
	for {
		entries, err := f.ReadDir(64)
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			if isImageExt(filepath.Ext(name)) {
				return true
			}
		}
		if err != nil {
			return false
		}
	}
}

func scanFolderImages(dirPath string) []string {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if !isImageExt(filepath.Ext(name)) {
			continue
		}
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		return naturalLess(names[i], names[j])
	})
	paths := make([]string, 0, len(names))
	for _, name := range names {
		abs, err := filepath.Abs(filepath.Join(dirPath, name))
		if err != nil {
			abs = filepath.Join(dirPath, name)
		}
		paths = append(paths, abs)
	}
	return paths
}

func buildImageItems(paths []string) []ImageItem {
	items := make([]ImageItem, 0, len(paths))
	for i, p := range paths {
		ext := strings.ToLower(filepath.Ext(p))
		items = append(items, ImageItem{
			Index: i,
			Name:  filepath.Base(p),
			IsGif: ext == ".gif",
			URL:   fmt.Sprintf("/image/%d", i),
		})
	}
	return items
}

func NewImageFolderState(dirPath string, workDir string, store *StateStore) (*MediaState, error) {
	absDir, err := filepath.Abs(dirPath)
	if err != nil {
		absDir = dirPath
	}
	paths := scanFolderImages(absDir)
	if len(paths) == 0 {
		return nil, errors.New("Nenhuma imagem encontrada nesta pasta.")
	}
	first := paths[0]
	ext := strings.ToLower(filepath.Ext(first))
	st := &MediaState{
		mediaPath:      first,
		fileKey:        first,
		mediaMime:      mimeForPath(first),
		mediaKind:      "image",
		ext:            ext,
		workDir:        workDir,
		stateStore:     store,
		resumeEnabled:  false,
		savedVolume:    1.0,
		audioTracks:    []AudioTrack{},
		subtitleTracks: []SubtitleTrack{},
		subtitleFiles:  make(map[int]string),
		embeddedReady:  make(chan struct{}),
		streamCancels:  make(map[activeStreamKey]map[int]context.CancelFunc),
		allCancels:     make(map[int]context.CancelFunc),
		imagePaths:     paths,
		images:         buildImageItems(paths),
		initialImgIdx:  0,
		folderName:     filepath.Base(absDir),
		autoSlideshow:  true,
	}
	close(st.embeddedReady)
	return st, nil
}

func NewMediaState(mediaPath, mediaMime string, extraSubs []string, workDir string, store *StateStore, resume bool) *MediaState {
	realKey, err := filepath.EvalSymlinks(mediaPath)
	if err != nil {
		realKey = mediaPath
	}
	ext := strings.ToLower(filepath.Ext(mediaPath))
	kind := "video"
	isAud := false
	switch {
	case isImageExt(ext):
		kind = "image"
	case strings.HasPrefix(mediaMime, "audio/"):
		kind = "audio"
		isAud = true
	}

	st := &MediaState{
		mediaPath:      mediaPath,
		fileKey:        realKey,
		mediaMime:      mediaMime,
		mediaKind:      kind,
		ext:            ext,
		isAudio:        isAud,
		workDir:        workDir,
		stateStore:     store,
		resumeEnabled:  resume && kind != "image",
		savedVolume:    1.0,
		audioTracks:    []AudioTrack{},
		subtitleTracks: []SubtitleTrack{},
		subtitleFiles:  make(map[int]string),
		embeddedReady:  make(chan struct{}),
		streamCancels:  make(map[activeStreamKey]map[int]context.CancelFunc),
		allCancels:     make(map[int]context.CancelFunc),
	}

	if kind == "image" {
		dir := filepath.Dir(mediaPath)
		paths := scanFolderImages(dir)
		foundIdx := -1
		for i, p := range paths {
			if p == mediaPath {
				foundIdx = i
				break
			}
		}
		if foundIdx == -1 {
			// Include hidden or edge-case opened file
			paths = append([]string{mediaPath}, paths...)
			foundIdx = 0
		}
		st.imagePaths = paths
		st.images = buildImageItems(paths)
		st.initialImgIdx = foundIdx
		st.folderName = filepath.Base(dir)
		close(st.embeddedReady)
		return st
	}

	// Parallelize independent I/O and probing tasks on video/audio startup
	var wg sync.WaitGroup
	var extSubs []preparedExtSub
	var prefetchedKeyframes []float64

	wg.Add(2)
	go func() {
		defer wg.Done()
		st.loadSavedState()
	}()
	go func() {
		defer wg.Done()
		extSubs = prepareExternalSubtitles(st.mediaPath, extraSubs, st.workDir)
	}()

	isMP4Family := st.ext == ".mp4" || st.ext == ".m4v" || st.ext == ".mov"
	if isMP4Family {
		wg.Add(1)
		go func() {
			defer wg.Done()
			prefetchedKeyframes = extractMP4Keyframes(st.mediaPath, 0)
		}()
	}

	st.probeMedia()
	wg.Wait()

	st.configureTranscode()
	if !st.transcodeMode && st.hasVideo && isMP4Family {
		if st.videoStreamIdx == 0 {
			st.keyframes = prefetchedKeyframes
		} else {
			st.keyframes = extractMP4Keyframes(st.mediaPath, st.videoStreamIdx)
		}
	}
	st.attachExternalSubtitles(extSubs)
	st.chooseInitialSubtitles()
	st.applySavedState()
	st.startEmbeddedSubExtraction()
	st.warmNativeScrubber()
	return st
}

func (m *MediaState) GetImagePath(idx int) (string, string, bool) {
	if idx < 0 || idx >= len(m.imagePaths) {
		return "", "", false
	}
	p := m.imagePaths[idx]
	return p, mimeForPath(p), true
}

func (m *MediaState) loadSavedState() {
	if m.stateStore == nil {
		return
	}
	ps := m.stateStore.Load()
	if ps.Global.Volume != nil {
		v := *ps.Global.Volume
		if v >= 0 && v <= 1 {
			m.savedVolume = v
		}
	}
	if ps.Global.Muted != nil {
		m.savedMuted = *ps.Global.Muted
	}
	if entry, ok := ps.Files[m.fileKey]; ok {
		cp := entry
		m.savedFileEntry = &cp
	}
}

func (m *MediaState) probeMedia() {
	ffprobePath, err := lookPathCached("ffprobe")
	if err != nil {
		return
	}
	out, err := exec.Command(
		ffprobePath,
		"-v", "quiet",
		"-print_format", "json",
		"-show_entries", "format=duration:stream=codec_type,codec_name,pix_fmt,channels,duration:stream_tags:stream_disposition=default,forced,attached_pic",
		m.mediaPath,
	).Output()
	if err != nil {
		return
	}
	var info ffprobeOutput
	if json.Unmarshal(out, &info) != nil {
		return
	}

	if d, err := strconv.ParseFloat(info.Format.Duration, 64); err == nil && d > 0 {
		m.duration = d
	}

	videoIdx := 0
	audioIdx := 0
	subIdx := 0

	for _, s := range info.Streams {
		codec := strings.ToLower(s.CodecName)
		tags := make(map[string]string, len(s.Tags))
		for k, v := range s.Tags {
			tags[strings.ToLower(k)] = v
		}
		isDefault := s.Disposition["default"] != 0
		isForced := s.Disposition["forced"] != 0
		isAttachedPic := s.Disposition["attached_pic"] != 0
		langRaw := tags["language"]
		langStr := langDisplay(langRaw)
		title := strings.TrimSpace(tags["title"])

		switch s.CodecType {
		case "video":
			if !isAttachedPic && !m.hasVideo {
				m.hasVideo = true
				m.videoStreamIdx = videoIdx
				m.videoCodec = codec
				m.videoPixFmt = strings.ToLower(s.PixFmt)
				if m.duration <= 0 {
					if d, err := strconv.ParseFloat(s.Duration, 64); err == nil && d > 0 {
						m.duration = d
					}
				}
			}
			videoIdx++

		case "audio":
			ch := s.Channels
			if ch == 0 {
				ch = 2
			}
			chStr := formatChannels(ch)
			codecStr := strings.ToUpper(codec)
			meta := strings.TrimSpace(codecStr + " " + chStr)

			var label string
			if title != "" && langStr != "" && !strings.Contains(strings.ToLower(title), strings.ToLower(langStr)) {
				label = langStr + " — " + title
			} else if title != "" {
				label = title
			} else if langStr != "" {
				label = langStr
			} else {
				label = fmt.Sprintf("Faixa %d", audioIdx+1)
			}

			shortLabel := langStr
			if shortLabel == "" {
				if title != "" {
					runes := []rune(title)
					if len(runes) > 16 {
						runes = runes[:16]
					}
					shortLabel = string(runes)
				} else {
					shortLabel = fmt.Sprintf("Áudio %d", audioIdx+1)
				}
			}

			m.audioTracks = append(m.audioTracks, AudioTrack{
				Index:          audioIdx,
				Codec:          codec,
				Channels:       ch,
				Language:       strings.ToLower(langRaw),
				Label:          label,
				ShortLabel:     shortLabel,
				Meta:           meta,
				IsDefault:      isDefault,
				NativePlayable: chromeNativeAudioCodecs[codec],
			})
			audioIdx++

		case "subtitle":
			supported := !bitmapSubCodecs[codec]
			var label string
			if title != "" && langStr != "" && !strings.Contains(strings.ToLower(title), strings.ToLower(langStr)) {
				label = langStr + " — " + title
			} else if title != "" {
				label = title
			} else if langStr != "" {
				label = langStr
			} else {
				label = fmt.Sprintf("Legenda %d", subIdx+1)
			}
			lowLabel := strings.ToLower(label)
			if isForced && !strings.Contains(lowLabel, "forç") && !strings.Contains(lowLabel, "forc") {
				label += " (Forçada)"
			}
			meta := ""
			if !supported {
				meta = "Imagem (não suportada)"
			} else if isDefault {
				meta = "Padrão"
			}
			srclang := "pt"
			lowLang := strings.ToLower(langRaw)
			if len(lowLang) >= 2 && lowLang != "und" {
				srclang = lowLang[:2]
			}
			sid := m.nextSubID
			m.nextSubID++
			m.subtitleTracks = append(m.subtitleTracks, SubtitleTrack{
				ID:        sid,
				Key:       fmt.Sprintf("embedded:%d", subIdx),
				Source:    "embedded",
				SubIndex:  subIdx,
				Codec:     codec,
				Language:  lowLang,
				SrcLang:   srclang,
				Label:     label,
				Meta:      meta,
				IsDefault: isDefault,
				IsForced:  isForced,
				Supported: supported,
				URL:       fmt.Sprintf("/subtitle/%d", sid),
			})
			subIdx++
		}
	}

	if m.hasVideo {
		m.isAudio = false
		m.mediaKind = "video"
	}

	if len(m.audioTracks) > 0 {
		initIdx := 0
		anyDefault := false
		for _, t := range m.audioTracks {
			if t.IsDefault {
				if !anyDefault {
					initIdx = t.Index
				}
				anyDefault = true
			}
		}
		m.initialAudioIdx = &initIdx

		first := m.audioTracks[0]
		zero := 0
		if len(m.audioTracks) == 1 {
			if first.NativePlayable {
				m.nativeAudioIdx = &zero
			}
		} else if first.NativePlayable && (first.IsDefault || !anyDefault) {
			m.nativeAudioIdx = &zero
		}
	}
}

type transcodeSnapshot struct {
	transcodeMode bool
	canCopyVideo  bool
	vaapiDevice   string
	vaapiLowPower bool
	useVaapiHwdec bool
	badge         string
}

func (m *MediaState) getTranscodeSnapshot() transcodeSnapshot {
	m.transcodeMu.RLock()
	defer m.transcodeMu.RUnlock()
	return transcodeSnapshot{
		transcodeMode: m.transcodeMode,
		canCopyVideo:  m.canCopyVideo,
		vaapiDevice:   m.vaapiDevice,
		vaapiLowPower: m.vaapiLowPower,
		useVaapiHwdec: m.useVaapiHwdec,
		badge:         m.transcodeBadge,
	}
}

func (m *MediaState) setupVideoEncoderLocked() {
	dev, lowPower := detectVaapiEncoder(m.stateStore)
	if dev != "" {
		m.vaapiDevice = dev
		m.vaapiLowPower = lowPower
		m.useVaapiHwdec = vaapiHwdecCodecs[m.videoCodec]
		m.transcodeBadge = "GPU VAAPI"
	} else {
		m.vaapiDevice = ""
		m.vaapiLowPower = false
		m.useVaapiHwdec = false
		m.transcodeBadge = "CPU"
	}
}

func (m *MediaState) configureTranscode() {
	if _, err := lookPathCached("ffmpeg"); err != nil {
		return
	}
	containerNative := chromeNativeContainers[m.ext]

	m.transcodeMu.Lock()
	defer m.transcodeMu.Unlock()

	if m.hasVideo {
		h264HighBit := m.videoCodec == "h264" && (strings.Contains(m.videoPixFmt, "10") || strings.Contains(m.videoPixFmt, "12"))
		hevcUnsafe := m.videoCodec == "hevc" && (!isStandard8Bit420(m.videoPixFmt) || m.ext == ".mkv")
		videoNative := chromeNativeVideoCodecs[m.videoCodec] && !h264HighBit && !hevcUnsafe
		if containerNative && videoNative {
			return
		}
		m.transcodeMode = true
		if m.videoCodec == "h264" && isStandard8Bit420(m.videoPixFmt) {
			m.canCopyVideo = true
			m.transcodeBadge = "REMUX"
			return
		}
		m.setupVideoEncoderLocked()
	} else if len(m.audioTracks) > 0 {
		nativeAudio := len(m.audioTracks) == 1 && isNativeAudioContainerCodec(m.ext, m.audioTracks[0].Codec)
		if !nativeAudio {
			m.transcodeMode = true
			m.transcodeBadge = "ÁUDIO"
		}
	}
}

func (m *MediaState) EnableFallbackTranscode() (bool, string, float64) {
	if _, err := lookPathCached("ffmpeg"); err != nil {
		return false, "", m.duration
	}

	m.transcodeMu.Lock()
	if !m.transcodeMode {
		m.transcodeMode = true
		m.canCopyVideo = false
		if m.hasVideo {
			m.setupVideoEncoderLocked()
		} else {
			m.transcodeBadge = "ÁUDIO"
		}
	}
	badge := m.transcodeBadge
	m.transcodeMu.Unlock()
	if m.hasVideo && !m.isAudio {
		m.warmNativeScrubber()
	}
	return true, badge, m.duration
}

type preparedExtSub struct {
	vttPath  string
	key      string
	source   string
	language string
	srclang  string
	label    string
	isCLI    bool
}

func prepareExternalSubtitles(mediaPath string, extraSubs []string, workDir string) []preparedExtSub {
	mediaBase := filepath.Base(mediaPath)
	videoStem := strings.TrimSuffix(mediaBase, filepath.Ext(mediaBase))
	found := discoverExternalSubtitles(mediaPath, extraSubs)
	if len(found) == 0 {
		return nil
	}
	out := make([]preparedExtSub, 0, len(found))
	for i, item := range found {
		raw, err := os.ReadFile(item.path)
		if err != nil {
			continue
		}
		outVtt := filepath.Join(workDir, fmt.Sprintf("ext_sub_%d.vtt", i))
		ext := strings.ToLower(filepath.Ext(item.path))
		if !convertSubtitleBytesToVtt(raw, ext, outVtt) {
			continue
		}
		label, langCode, srclang := parseExternalSubLabel(item.path, videoStem)
		src := "external"
		if item.isCLI {
			src = "cli"
		}
		out = append(out, preparedExtSub{
			vttPath:  outVtt,
			key:      "external:" + filepath.Base(item.path),
			source:   src,
			language: langCode,
			srclang:  srclang,
			label:    label,
			isCLI:    item.isCLI,
		})
	}
	return out
}

func (m *MediaState) attachExternalSubtitles(subs []preparedExtSub) {
	for _, item := range subs {
		sid := m.nextSubID
		m.nextSubID++
		m.subtitleFiles[sid] = item.vttPath
		m.subtitleTracks = append(m.subtitleTracks, SubtitleTrack{
			ID:        sid,
			Key:       item.key,
			Source:    item.source,
			Language:  item.language,
			SrcLang:   item.srclang,
			Label:     item.label,
			Meta:      "Externa",
			IsDefault: item.isCLI,
			Supported: true,
			URL:       fmt.Sprintf("/subtitle/%d", sid),
		})
	}
}

func (m *MediaState) chooseInitialSubtitles() {
	var supported, cliSubs, extSubs, embDef []SubtitleTrack
	for _, s := range m.subtitleTracks {
		if !s.Supported {
			continue
		}
		supported = append(supported, s)
		switch s.Source {
		case "cli":
			cliSubs = append(cliSubs, s)
		case "external":
			extSubs = append(extSubs, s)
		case "embedded":
			if s.IsDefault {
				embDef = append(embDef, s)
			}
		}
	}
	if len(supported) == 0 {
		return
	}

	if len(cliSubs) > 0 {
		id := cliSubs[0].ID
		m.initialSubID = &id
	} else if len(extSubs) > 0 {
		chosen := extSubs[0].ID
		for _, s := range extSubs {
			if isPortugueseSub(s) {
				chosen = s.ID
				break
			}
		}
		m.initialSubID = &chosen
	} else if len(embDef) > 0 {
		id := embDef[0].ID
		m.initialSubID = &id
	}

	if m.initialSubID != nil {
		id := *m.initialSubID
		m.preferredSubID = &id
	} else {
		chosen := supported[0].ID
		found := false
		for _, s := range supported {
			if isPortugueseSub(s) && !s.IsForced {
				chosen = s.ID
				found = true
				break
			}
		}
		if !found {
			for _, s := range supported {
				if !s.IsForced {
					chosen = s.ID
					break
				}
			}
		}
		m.preferredSubID = &chosen
	}
}

func (m *MediaState) applySavedState() {
	saved := m.savedFileEntry
	if saved == nil {
		return
	}

	if m.resumeEnabled && saved.Position >= 3.0 {
		effDur := m.duration
		if effDur <= 0 {
			effDur = saved.Duration
		}
		if !isNearEnd(saved.Position, effDur) {
			pos := saved.Position
			if effDur > 1 && pos > effDur-1 {
				pos = effDur - 1
			}
			m.resumePosition = pos
		}
	}

	if saved.AudioIdx != nil {
		for _, t := range m.audioTracks {
			if t.Index == *saved.AudioIdx {
				idx := *saved.AudioIdx
				m.initialAudioIdx = &idx
				break
			}
		}
	}

	hasCLI := false
	for _, s := range m.subtitleTracks {
		if s.Source == "cli" && s.Supported {
			hasCLI = true
			break
		}
	}
	if !hasCLI && saved.SubKey != "" {
		if saved.SubKey == "off" {
			m.initialSubID = nil
		} else {
			for _, s := range m.subtitleTracks {
				if s.Supported && s.Key == saved.SubKey {
					id := s.ID
					m.initialSubID = &id
					m.preferredSubID = &id
					break
				}
			}
		}
	}
}

func (m *MediaState) startEmbeddedSubExtraction() {
	var embedded []SubtitleTrack
	for _, s := range m.subtitleTracks {
		if s.Source == "embedded" && s.Supported {
			embedded = append(embedded, s)
		}
	}
	ffmpegPath, err := lookPathCached("ffmpeg")
	if len(embedded) == 0 || err != nil {
		close(m.embeddedReady)
		return
	}

	m.bgWg.Add(1)
	go func() {
		defer m.bgWg.Done()
		defer close(m.embeddedReady)
		ctx, cancel := context.WithCancel(context.Background())
		cid := m.registerCancel(cancel, "", 0)
		defer m.unregisterCancel(cid, "", 0)
		defer cancel()

		args := []string{"-y", "-hide_banner", "-loglevel", "error", "-i", m.mediaPath}
		type outPair struct {
			sub  SubtitleTrack
			path string
		}
		outputs := make([]outPair, 0, len(embedded))
		for _, s := range embedded {
			outPath := filepath.Join(m.workDir, fmt.Sprintf("sub_%d.vtt", s.ID))
			args = append(args, "-map", fmt.Sprintf("0:s:%d", s.SubIndex), "-vn", "-an", "-dn", "-f", "webvtt", outPath)
			outputs = append(outputs, outPair{s, outPath})
		}

		cmd := exec.CommandContext(ctx, ffmpegPath, args...)
		if cmd.Run() == nil {
			m.subMu.Lock()
			for _, op := range outputs {
				if _, err := os.Stat(op.path); err == nil {
					m.subtitleFiles[op.sub.ID] = op.path
				}
			}
			m.subMu.Unlock()
			return
		}

		for _, op := range outputs {
			if ctx.Err() != nil {
				return
			}
			cmdOne := exec.CommandContext(
				ctx, ffmpegPath,
				"-y", "-hide_banner", "-loglevel", "error",
				"-i", m.mediaPath,
				"-map", fmt.Sprintf("0:s:%d", op.sub.SubIndex), "-vn", "-an", "-dn",
				"-f", "webvtt", op.path,
			)
			if cmdOne.Run() == nil {
				if _, err := os.Stat(op.path); err == nil {
					m.subMu.Lock()
					m.subtitleFiles[op.sub.ID] = op.path
					m.subMu.Unlock()
				}
			}
		}
	}()
}

func (m *MediaState) AddUploadedSubtitle(filename string, raw []byte) (SubtitleTrack, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	if !subtitleExtensions[ext] {
		return SubtitleTrack{}, errors.New("Extensão não suportada")
	}

	m.subMu.Lock()
	sid := m.nextSubID
	m.nextSubID++
	m.subMu.Unlock()

	outVtt := filepath.Join(m.workDir, fmt.Sprintf("sub_%d.vtt", sid))
	if !convertSubtitleBytesToVtt(raw, ext, outVtt) {
		return SubtitleTrack{}, errors.New("Não foi possível converter a legenda")
	}

	mediaBase := filepath.Base(m.mediaPath)
	videoStem := strings.TrimSuffix(mediaBase, filepath.Ext(mediaBase))
	label, langCode, srclang := parseExternalSubLabel(filename, videoStem)
	if label == "" {
		label = strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
	}

	sub := SubtitleTrack{
		ID:        sid,
		Source:    "upload",
		Language:  langCode,
		SrcLang:   srclang,
		Label:     label,
		Meta:      "Carregada",
		Supported: true,
		URL:       fmt.Sprintf("/subtitle/%d", sid),
	}

	m.subMu.Lock()
	m.subtitleFiles[sid] = outVtt
	m.subtitleTracks = append(m.subtitleTracks, sub)
	m.subMu.Unlock()
	return sub, nil
}

func (m *MediaState) AddSubtitleFromFile(filePath string) (SubtitleTrack, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return SubtitleTrack{}, errors.New("Não foi possível ler o arquivo de legenda")
	}
	sub, err := m.AddUploadedSubtitle(filepath.Base(filePath), raw)
	if err != nil {
		return SubtitleTrack{}, err
	}
	m.subMu.Lock()
	for i := range m.subtitleTracks {
		if m.subtitleTracks[i].ID == sub.ID {
			m.subtitleTracks[i].Key = "external:" + filepath.Base(filePath)
			m.subtitleTracks[i].Meta = "Externa"
			sub = m.subtitleTracks[i]
			break
		}
	}
	m.subMu.Unlock()
	return sub, nil
}

func (m *MediaState) GetSubtitleVttPath(sid int) string {
	m.subMu.Lock()
	p := m.subtitleFiles[sid]
	m.subMu.Unlock()
	if p != "" {
		return p
	}
	<-m.embeddedReady
	m.subMu.Lock()
	p = m.subtitleFiles[sid]
	m.subMu.Unlock()
	return p
}

func (m *MediaState) registerCancel(cancel context.CancelFunc, kind string, sid int) int {
	m.procMu.Lock()
	defer m.procMu.Unlock()
	if m.closed {
		cancel()
		return 0
	}
	m.cancelSeq++
	id := m.cancelSeq
	m.allCancels[id] = cancel

	if kind != "" {
		for k, cancels := range m.streamCancels {
			if k.kind == kind && k.sid < sid {
				for _, c := range cancels {
					c()
				}
				delete(m.streamCancels, k)
			}
		}
		key := activeStreamKey{kind: kind, sid: sid}
		if m.streamCancels[key] == nil {
			m.streamCancels[key] = make(map[int]context.CancelFunc)
		}
		m.streamCancels[key][id] = cancel
	}
	return id
}

func (m *MediaState) unregisterCancel(id int, kind string, sid int) {
	m.procMu.Lock()
	defer m.procMu.Unlock()
	delete(m.allCancels, id)
	if kind != "" {
		key := activeStreamKey{kind: kind, sid: sid}
		if cancels, ok := m.streamCancels[key]; ok {
			delete(cancels, id)
			if len(cancels) == 0 {
				delete(m.streamCancels, key)
			}
		}
	}
}

func (m *MediaState) Cleanup() {
	m.procMu.Lock()
	m.closed = true
	cancels := make([]context.CancelFunc, 0, len(m.allCancels))
	for _, c := range m.allCancels {
		cancels = append(cancels, c)
	}
	m.allCancels = make(map[int]context.CancelFunc)
	m.streamCancels = make(map[activeStreamKey]map[int]context.CancelFunc)
	workDir := m.workDir
	m.procMu.Unlock()

	for _, c := range cancels {
		c()
	}
	m.bgWg.Wait()

	m.scrubberMu.Lock()
	sc := m.scrubber
	m.scrubber = nil
	m.scrubberTried = true
	m.scrubberMu.Unlock()
	if sc != nil {
		sc.Close()
	}
	if workDir != "" {
		_ = os.RemoveAll(workDir)
	}
}

func (m *MediaState) FrontendConfig() FrontendConfig {
	m.subMu.Lock()
	subs := make([]SubtitleTrack, len(m.subtitleTracks))
	copy(subs, m.subtitleTracks)
	m.subMu.Unlock()

	tc := m.getTranscodeSnapshot()

	cfg := FrontendConfig{
		HasMedia:        true,
		MediaKind:       m.mediaKind,
		Title:           filepath.Base(m.mediaPath),
		IsAudio:         m.isAudio,
		TranscodeMode:   tc.transcodeMode,
		TranscodeBadge:  tc.badge,
		Duration:        m.duration,
		ResumePosition:  m.resumePosition,
		SavedVolume:     m.savedVolume,
		SavedMuted:      m.savedMuted,
		AudioTracks:     m.audioTracks,
		NativeAudioIdx:  m.nativeAudioIdx,
		InitialAudioIdx: m.initialAudioIdx,
		SubtitleTracks:  subs,
		InitialSubID:    m.initialSubID,
		PreferredSubID:  m.preferredSubID,
		Keyframes:       m.keyframes,
	}
	if m.mediaKind == "image" {
		cfg.Images = m.images
		cfg.InitialImageIdx = m.initialImgIdx
		cfg.FolderName = m.folderName
		cfg.AutoSlideshow = m.autoSlideshow
		cfg.SlideshowInterval = 5
	}
	return cfg
}

const maxCachedPreviewFrames = 128

type cachedPreviewFrame struct {
	data []byte
	pts  float64
}

func (m *MediaState) GetCachedFrame(bucket int64) (cachedPreviewFrame, bool) {
	m.frameMu.Lock()
	defer m.frameMu.Unlock()
	if m.frameCache == nil {
		return cachedPreviewFrame{}, false
	}
	f, ok := m.frameCache[bucket]
	if ok && len(m.frameOrder) > 1 && m.frameOrder[len(m.frameOrder)-1] != bucket {
		for i, k := range m.frameOrder {
			if k == bucket {
				m.frameOrder = append(m.frameOrder[:i], m.frameOrder[i+1:]...)
				m.frameOrder = append(m.frameOrder, bucket)
				break
			}
		}
	}
	return f, ok
}

func (m *MediaState) PutCachedFrame(bucket int64, data []byte, pts float64) {
	if len(data) == 0 {
		return
	}
	m.frameMu.Lock()
	defer m.frameMu.Unlock()
	if m.frameCache == nil {
		m.frameCache = make(map[int64]cachedPreviewFrame, maxCachedPreviewFrames)
	}
	entry := cachedPreviewFrame{data: data, pts: pts}
	if _, exists := m.frameCache[bucket]; exists {
		m.frameCache[bucket] = entry
		for i, k := range m.frameOrder {
			if k == bucket {
				m.frameOrder = append(m.frameOrder[:i], m.frameOrder[i+1:]...)
				m.frameOrder = append(m.frameOrder, bucket)
				break
			}
		}
		return
	}
	if len(m.frameOrder) >= maxCachedPreviewFrames {
		oldest := m.frameOrder[0]
		m.frameOrder = m.frameOrder[1:]
		delete(m.frameCache, oldest)
	}
	m.frameCache[bucket] = entry
	m.frameOrder = append(m.frameOrder, bucket)
}

const maxScrubPreviewWidth = 1920

func (m *MediaState) resolveVaapiDeviceForScrub() string {
	tc := m.getTranscodeSnapshot()
	if tc.vaapiDevice != "" && tc.useVaapiHwdec {
		return tc.vaapiDevice
	}
	if vaapiHwdecCodecs[m.videoCodec] {
		if dev, _ := detectVaapiEncoder(m.stateStore); dev != "" {
			return dev
		}
	}
	return ""
}

func (m *MediaState) getOrOpenScrubber() *nativeScrubber {
	m.scrubberMu.Lock()
	defer m.scrubberMu.Unlock()
	if m.scrubber != nil || m.scrubberTried {
		return m.scrubber
	}
	m.procMu.Lock()
	closed := m.closed
	m.procMu.Unlock()
	if closed {
		m.scrubberTried = true
		return nil
	}

	m.scrubberTried = true
	vaapiDev := m.resolveVaapiDeviceForScrub()
	m.scrubber = newNativeScrubber(m.mediaPath, m.videoStreamIdx, vaapiDev, maxScrubPreviewWidth)
	return m.scrubber
}

func (m *MediaState) warmNativeScrubber() {
	tc := m.getTranscodeSnapshot()
	if !tc.transcodeMode || !m.hasVideo || m.isAudio || m.mediaKind == "image" {
		return
	}
	m.procMu.Lock()
	if m.closed {
		m.procMu.Unlock()
		return
	}
	m.bgWg.Add(1)
	m.procMu.Unlock()

	go func() {
		defer m.bgWg.Done()
		ctx, cancel := context.WithCancel(context.Background())
		cancelID := m.registerCancel(cancel, "", 0)
		if cancelID == 0 {
			return
		}
		defer m.unregisterCancel(cancelID, "", 0)
		defer cancel()

		select {
		case <-ctx.Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
		_ = m.getOrOpenScrubber()
	}()
}

func (m *MediaState) ExtractNativeFrame(targetSec float64, fastMode bool) ([]byte, float64, error) {
	sc := m.getOrOpenScrubber()
	if sc == nil {
		return nil, targetSec, errors.New("native scrubber unavailable")
	}
	return sc.ExtractFrame(targetSec, fastMode)
}
