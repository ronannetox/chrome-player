package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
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

	ffmpegPath, err := exec.LookPath("ffmpeg")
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

type FrontendConfig struct {
	HasMedia        bool            `json:"hasMedia"`
	Title           string          `json:"title"`
	IsAudio         bool            `json:"isAudio"`
	TranscodeMode   bool            `json:"transcodeMode"`
	TranscodeBadge  string          `json:"transcodeBadge"`
	Duration        float64         `json:"duration"`
	ResumePosition  float64         `json:"resumePosition"`
	SavedVolume     float64         `json:"savedVolume"`
	SavedMuted      bool            `json:"savedMuted"`
	AudioTracks     []AudioTrack    `json:"audioTracks"`
	NativeAudioIdx  *int            `json:"nativeAudioIdx"`
	InitialAudioIdx *int            `json:"initialAudioIdx"`
	SubtitleTracks  []SubtitleTrack `json:"subtitleTracks"`
	InitialSubID    *int            `json:"initialSubId"`
	PreferredSubID  *int            `json:"preferredSubId"`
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
	ext           string
	isAudio       bool
	workDir       string
	stateStore    *StateStore
	resumeEnabled bool

	duration    float64
	hasVideo    bool
	videoCodec  string
	videoPixFmt string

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
	nextSubID      int
	embeddedReady  chan struct{}

	procMu        sync.Mutex
	streamCancels map[activeStreamKey][]context.CancelFunc
	allCancels    map[int]context.CancelFunc
	cancelSeq     int
	closed        bool
}

func NewMediaState(mediaPath, mediaMime string, extraSubs []string, workDir string, store *StateStore, resume bool) *MediaState {
	realKey, err := filepath.EvalSymlinks(mediaPath)
	if err != nil {
		realKey = mediaPath
	}
	st := &MediaState{
		mediaPath:      mediaPath,
		fileKey:        realKey,
		mediaMime:      mediaMime,
		ext:            strings.ToLower(filepath.Ext(mediaPath)),
		isAudio:        strings.HasPrefix(mediaMime, "audio/"),
		workDir:        workDir,
		stateStore:     store,
		resumeEnabled:  resume,
		savedVolume:    1.0,
		audioTracks:    []AudioTrack{},
		subtitleTracks: []SubtitleTrack{},
		subtitleFiles:  make(map[int]string),
		embeddedReady:  make(chan struct{}),
		streamCancels:  make(map[activeStreamKey][]context.CancelFunc),
		allCancels:     make(map[int]context.CancelFunc),
	}

	st.loadSavedState()
	st.probeMedia()
	st.configureTranscode()
	st.loadExternalSubtitles(extraSubs)
	st.chooseInitialSubtitles()
	st.applySavedState()
	st.startEmbeddedSubExtraction()
	return st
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
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		return
	}
	out, err := exec.Command(
		ffprobePath,
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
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
				m.videoCodec = codec
				m.videoPixFmt = strings.ToLower(s.PixFmt)
				if m.duration <= 0 {
					if d, err := strconv.ParseFloat(s.Duration, 64); err == nil && d > 0 {
						m.duration = d
					}
				}
			}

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

func (m *MediaState) configureTranscode() {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return
	}
	containerNative := chromeNativeContainers[m.ext]

	if m.hasVideo {
		h26410Bit := m.videoCodec == "h264" && strings.Contains(m.videoPixFmt, "10")
		videoNative := chromeNativeVideoCodecs[m.videoCodec] && !h26410Bit
		if containerNative && videoNative {
			return
		}
		m.transcodeMode = true
		if m.videoCodec == "h264" && (m.videoPixFmt == "" || m.videoPixFmt == "yuv420p" || m.videoPixFmt == "nv12" || m.videoPixFmt == "yuvj420p") {
			m.canCopyVideo = true
			m.transcodeBadge = "REMUX"
			return
		}
		dev, lowPower := detectVaapiEncoder(m.stateStore)
		if dev != "" {
			m.vaapiDevice = dev
			m.vaapiLowPower = lowPower
			m.useVaapiHwdec = vaapiHwdecCodecs[m.videoCodec]
			m.transcodeBadge = "GPU VAAPI"
		} else {
			m.transcodeBadge = "CPU"
		}
	} else if !containerNative && len(m.audioTracks) > 0 {
		m.transcodeMode = true
		m.transcodeBadge = "ÁUDIO"
	}
}

func (m *MediaState) loadExternalSubtitles(extraSubs []string) {
	mediaBase := filepath.Base(m.mediaPath)
	videoStem := strings.TrimSuffix(mediaBase, filepath.Ext(mediaBase))
	found := discoverExternalSubtitles(m.mediaPath, extraSubs)
	for _, item := range found {
		raw, err := os.ReadFile(item.path)
		if err != nil {
			continue
		}
		sid := m.nextSubID
		m.nextSubID++
		outVtt := filepath.Join(m.workDir, fmt.Sprintf("sub_%d.vtt", sid))
		ext := strings.ToLower(filepath.Ext(item.path))
		if !convertSubtitleBytesToVtt(raw, ext, outVtt) {
			continue
		}
		label, langCode, srclang := parseExternalSubLabel(item.path, videoStem)
		src := "external"
		if item.isCLI {
			src = "cli"
		}
		m.subtitleFiles[sid] = outVtt
		m.subtitleTracks = append(m.subtitleTracks, SubtitleTrack{
			ID:        sid,
			Key:       "external:" + filepath.Base(item.path),
			Source:    src,
			Language:  langCode,
			SrcLang:   srclang,
			Label:     label,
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
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if len(embedded) == 0 || err != nil {
		close(m.embeddedReady)
		return
	}

	go func() {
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
		m.streamCancels[key] = append(m.streamCancels[key], cancel)
	}
	return id
}

func (m *MediaState) unregisterCancel(id int, kind string, sid int) {
	m.procMu.Lock()
	defer m.procMu.Unlock()
	delete(m.allCancels, id)
	if kind != "" {
		key := activeStreamKey{kind: kind, sid: sid}
		if len(m.streamCancels[key]) <= 1 {
			delete(m.streamCancels, key)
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
	m.streamCancels = make(map[activeStreamKey][]context.CancelFunc)
	m.procMu.Unlock()

	for _, c := range cancels {
		c()
	}
}

func (m *MediaState) FrontendConfig() FrontendConfig {
	m.subMu.Lock()
	subs := make([]SubtitleTrack, len(m.subtitleTracks))
	copy(subs, m.subtitleTracks)
	m.subMu.Unlock()

	return FrontendConfig{
		HasMedia:        true,
		Title:           filepath.Base(m.mediaPath),
		IsAudio:         m.isAudio,
		TranscodeMode:   m.transcodeMode,
		TranscodeBadge:  m.transcodeBadge,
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
	}
}
