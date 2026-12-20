package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"math"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/player.html
var playerHTMLTemplate string

type AppContext struct {
	workRoot   string
	stateStore *StateStore
	resume     bool

	stateMu    sync.Mutex
	state      *MediaState
	sessionSeq int

	initDone       chan struct{}
	dialogMu       sync.Mutex
	dialogCancelMu sync.Mutex
	dialogCancel   context.CancelFunc
	bgWg           sync.WaitGroup
}

func NewAppContext(workRoot string, store *StateStore, resume bool) *AppContext {
	return &AppContext{
		workRoot:   workRoot,
		stateStore: store,
		resume:     resume,
		initDone:   make(chan struct{}),
	}
}

func (a *AppContext) MarkInitDone() {
	select {
	case <-a.initDone:
	default:
		close(a.initDone)
	}
}

func (a *AppContext) WaitInit() {
	<-a.initDone
}

func (a *AppContext) GetState() *MediaState {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.state
}

func (a *AppContext) OpenFile(mediaPath string, extraSubs []string) *MediaState {
	absPath, _ := filepath.Abs(mediaPath)
	ext := strings.ToLower(filepath.Ext(absPath))
	mtype := mimeOverrides[ext]
	if mtype == "" {
		mtype = mime.TypeByExtension(ext)
	}
	if mtype == "" {
		mtype = "video/mp4"
	}

	a.stateMu.Lock()
	a.sessionSeq++
	workDir := filepath.Join(a.workRoot, fmt.Sprintf("s_%d", a.sessionSeq))
	a.stateMu.Unlock()
	_ = os.MkdirAll(workDir, 0o755)

	newState := NewMediaState(absPath, mtype, extraSubs, workDir, a.stateStore, a.resume)

	a.stateMu.Lock()
	oldState := a.state
	a.state = newState
	a.stateMu.Unlock()

	if oldState != nil {
		a.bgWg.Add(1)
		go func(old *MediaState) {
			defer a.bgWg.Done()
			old.Cleanup()
		}(oldState)
	}
	if a.stateStore != nil {
		dir := filepath.Dir(absPath)
		a.bgWg.Add(1)
		go func(d string) {
			defer a.bgWg.Done()
			a.stateStore.SaveLastDir(d)
		}(dir)
	}
	return newState
}

func (a *AppContext) OpenFolder(dirPath string) (*MediaState, error) {
	absDir, _ := filepath.Abs(dirPath)

	a.stateMu.Lock()
	a.sessionSeq++
	workDir := filepath.Join(a.workRoot, fmt.Sprintf("s_%d", a.sessionSeq))
	a.stateMu.Unlock()
	_ = os.MkdirAll(workDir, 0o755)

	newState, err := NewImageFolderState(absDir, workDir, a.stateStore)
	if err != nil {
		return nil, err
	}

	a.stateMu.Lock()
	oldState := a.state
	a.state = newState
	a.stateMu.Unlock()

	if oldState != nil {
		a.bgWg.Add(1)
		go func(old *MediaState) {
			defer a.bgWg.Done()
			old.Cleanup()
		}(oldState)
	}
	if a.stateStore != nil {
		a.bgWg.Add(1)
		go func(d string) {
			defer a.bgWg.Done()
			a.stateStore.SaveLastDir(d)
		}(absDir)
	}
	return newState, nil
}

func (a *AppContext) beginDialog(parent context.Context) (context.Context, func()) {
	dctx, cancel := context.WithCancel(parent)
	a.dialogCancelMu.Lock()
	a.dialogCancel = cancel
	a.dialogCancelMu.Unlock()
	return dctx, func() {
		a.dialogCancelMu.Lock()
		a.dialogCancel = nil
		a.dialogCancelMu.Unlock()
		cancel()
	}
}

func (a *AppContext) CancelDialog() {
	a.dialogCancelMu.Lock()
	cancel := a.dialogCancel
	a.dialogCancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *AppContext) PromptAndOpen(ctx context.Context) map[string]any {
	if !a.dialogMu.TryLock() {
		return map[string]any{"ok": false, "busy": true}
	}
	defer a.dialogMu.Unlock()

	cur := a.GetState()
	initialDir := ""
	if cur != nil {
		initialDir = filepath.Dir(cur.mediaPath)
	} else if a.stateStore != nil {
		initialDir = a.stateStore.GetLastDir()
	}

	dctx, finish := a.beginDialog(ctx)
	defer finish()
	chosen := pickMediaFile(dctx, initialDir)
	if chosen == "" {
		return map[string]any{"ok": false, "cancelled": true}
	}
	if !isMediaExt(filepath.Ext(chosen)) {
		return map[string]any{"ok": false, "error": "Selecione um arquivo de vídeo, áudio ou imagem válido."}
	}
	newState := a.OpenFile(chosen, nil)
	return map[string]any{"ok": true, "config": newState.FrontendConfig()}
}

func (a *AppContext) PromptAndOpenFolder(ctx context.Context) map[string]any {
	if !a.dialogMu.TryLock() {
		return map[string]any{"ok": false, "busy": true}
	}
	defer a.dialogMu.Unlock()

	cur := a.GetState()
	initialDir := ""
	if cur != nil {
		initialDir = filepath.Dir(cur.mediaPath)
	} else if a.stateStore != nil {
		initialDir = a.stateStore.GetLastDir()
	}

	dctx, finish := a.beginDialog(ctx)
	defer finish()
	chosen := pickImageFolder(dctx, initialDir)
	if chosen == "" {
		return map[string]any{"ok": false, "cancelled": true}
	}
	newState, err := a.OpenFolder(chosen)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "config": newState.FrontendConfig()}
}

func (a *AppContext) PromptAndLoadSubtitle(ctx context.Context) map[string]any {
	st := a.GetState()
	if st == nil {
		return map[string]any{"ok": false, "error": "Nenhum vídeo carregado."}
	}
	if !a.dialogMu.TryLock() {
		return map[string]any{"ok": false, "busy": true}
	}
	defer a.dialogMu.Unlock()

	dctx, finish := a.beginDialog(ctx)
	defer finish()
	chosen, hasPicker := pickSubtitleFile(dctx, filepath.Dir(st.mediaPath))
	if !hasPicker {
		return map[string]any{"ok": false, "fallback": true}
	}
	if chosen == "" {
		return map[string]any{"ok": false, "cancelled": true}
	}
	sub, err := st.AddSubtitleFromFile(chosen)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "subtitle": sub}
}

func (a *AppContext) Cleanup() {
	a.CancelDialog()
	if st := a.GetState(); st != nil {
		st.Cleanup()
	}
	a.bgWg.Wait()
}

type flushWriter struct {
	w http.ResponseWriter
	f http.Flusher
}

func (fw flushWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	if fw.f != nil {
		fw.f.Flush()
	}
	return n, err
}

func buildAudioEncodeArgs(channels int, codec string) []string {
	var layout string
	var outCh string
	var bitrate string

	switch {
	case channels == 1:
		layout = "mono"
		outCh = "1"
		if codec == "libopus" {
			bitrate = "96k"
		} else {
			bitrate = "128k"
		}
	case channels >= 7:
		layout = "7.1"
		outCh = "8"
		if codec == "libopus" {
			bitrate = "448k"
		} else {
			bitrate = "512k"
		}
	case channels >= 3:
		layout = "5.1"
		outCh = "6"
		if codec == "libopus" {
			bitrate = "320k"
		} else {
			bitrate = "384k"
		}
	default:
		layout = "stereo"
		outCh = "2"
		if codec == "libopus" {
			bitrate = "160k"
		} else {
			bitrate = "192k"
		}
	}

	af := "aformat=channel_layouts=" + layout
	if codec == "aac" {
		af = "aformat=sample_rates=48000|44100:channel_layouts=" + layout
	}
	return []string{"-af", af, "-ac", outCh, "-c:a", codec, "-b:a", bitrate}
}

type sessionLifecycle interface {
	ClientConnected() bool
	ClientDisconnected()
	Done() <-chan struct{}
}

func previewFrameRate(duration float64) float64 {
	switch {
	case duration > 0 && duration <= 120:
		return 25.0 // 0.04s precision
	case duration > 0 && duration <= 900:
		return 12.0 // ~0.08s precision
	default:
		return 5.0 // 0.20s precision
	}
}

func parseShowinfoPTS(stderr string, seekT, duration float64) float64 {
	idx := strings.Index(stderr, "pts_time:")
	if idx < 0 {
		return seekT
	}
	s := stderr[idx+len("pts_time:"):]
	end := 0
	for end < len(s) {
		c := s[end]
		if (c >= '0' && c <= '9') || c == '.' || (end == 0 && c == '-') {
			end++
		} else {
			break
		}
	}
	if end == 0 {
		return seekT
	}
	parsed, err := strconv.ParseFloat(s[:end], 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 0 {
		return seekT
	}
	if duration > 0 && parsed > duration+1.0 {
		return seekT
	}
	if math.Abs(parsed-seekT) > 30.0 {
		return seekT
	}
	return parsed
}

func runFrameFFmpeg(ctx context.Context, ffmpegPath string, args []string, seekT, duration float64) ([]byte, float64, error) {
	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil || stdout.Len() == 0 {
		return nil, seekT, err
	}
	pts := parseShowinfoPTS(stderr.String(), seekT, duration)
	return stdout.Bytes(), pts, nil
}

func extractPreviewFrame(ctx context.Context, ffmpegPath string, st *MediaState, seekT float64, fastMode bool) ([]byte, float64, error) {
	tc := st.getTranscodeSnapshot()
	vaapiDev := tc.vaapiDevice
	useVaapi := vaapiDev != "" && tc.useVaapiHwdec
	if !useVaapi && vaapiDev == "" && vaapiHwdecCodecs[st.videoCodec] {
		if dev, _ := detectVaapiEncoder(st.stateStore); dev != "" {
			vaapiDev = dev
			useVaapi = true
		}
	}

	// Prefer Intel GPU VAAPI hardware decode + GPU downscale for 4K / HEVC / 10-bit videos
	if useVaapi {
		args := []string{
			"-hide_banner", "-loglevel", "info",
			"-probesize", "65536", "-analyzeduration", "0",
			"-hwaccel", "vaapi",
			"-hwaccel_device", vaapiDev,
			"-hwaccel_output_format", "vaapi",
		}
		if fastMode {
			args = append(args, "-noaccurate_seek", "-copyts", "-skip_frame", "nokey")
		}
		args = append(args,
			"-ss", fmt.Sprintf("%.3f", seekT),
			"-i", st.mediaPath,
			"-map", fmt.Sprintf("0:v:%d", st.videoStreamIdx),
			"-frames:v", "1",
			"-vf", "scale_vaapi=w='min(1920,iw)':h=-2:format=nv12,hwdownload,format=nv12,showinfo,format=yuvj420p",
			"-f", "image2pipe",
			"-vcodec", "mjpeg",
			"-q:v", "3",
			"-an", "-sn", "-dn",
			"pipe:1",
		)
		if out, pts, err := runFrameFFmpeg(ctx, ffmpegPath, args, seekT, st.duration); err == nil && len(out) > 0 {
			return out, pts, nil
		}
		if ctx.Err() != nil {
			return nil, seekT, ctx.Err()
		}
	}

	// CPU fallback (uses all threads + explicit yuvj420p conversion for 10-bit sources)
	args := []string{
		"-hide_banner", "-loglevel", "info",
		"-probesize", "65536", "-analyzeduration", "0",
		"-threads", "0",
		"-flags2", "fast",
	}
	if fastMode {
		args = append(args, "-noaccurate_seek", "-copyts", "-skip_frame", "nokey")
	}
	args = append(args,
		"-ss", fmt.Sprintf("%.3f", seekT),
		"-i", st.mediaPath,
		"-map", fmt.Sprintf("0:v:%d", st.videoStreamIdx),
		"-frames:v", "1",
		"-vf", "scale='min(1920,iw)':-2:flags=fast_bilinear,showinfo,format=yuvj420p",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"-q:v", "3",
		"-an", "-sn", "-dn",
		"pipe:1",
	)
	return runFrameFFmpeg(ctx, ffmpegPath, args, seekT, st.duration)
}

func makeHandler(app *AppContext) http.Handler {
	return makeHandlerWithLifecycle(app, nil)
}

func makeHandlerWithLifecycle(app *AppContext, lc sessionLifecycle) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		app.WaitInit()
		st := app.GetState()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")

		var cfg FrontendConfig
		var title string
		videoAttrs := `playsinline disablePictureInPicture`
		audioDisplay := "none"

		if st == nil {
			title = "Chrome Player"
			cfg = FrontendConfig{
				HasMedia:       false,
				Title:          title,
				SavedVolume:    1.0,
				AudioTracks:    []AudioTrack{},
				SubtitleTracks: []SubtitleTrack{},
			}
		} else {
			cfg = st.FrontendConfig()
			title = cfg.Title
			isAV := st.mediaKind == "video" || st.mediaKind == "audio"
			if isAV && !cfg.TranscodeMode {
				useNativeAutoplay := cfg.InitialAudioIdx == nil ||
					(cfg.NativeAudioIdx != nil && *cfg.InitialAudioIdx == *cfg.NativeAudioIdx)
				videoAttrs = `src="/media" playsinline disablePictureInPicture`
				if useNativeAutoplay {
					videoAttrs += " autoplay"
				}
			}
			if st.isAudio {
				audioDisplay = "flex"
			}
		}

		cfg.Window = DefaultWindowConfig.normalized()
		if lc != nil {
			cfg.DaemonMode = true
		}
		cfgBytes, _ := json.Marshal(cfg)
		cfgJSON := strings.ReplaceAll(string(cfgBytes), "</", `<\/`)

		page := strings.NewReplacer(
			"__TITLE__", html.EscapeString(title),
			"__AUDIO_DISPLAY__", audioDisplay,
			"__VIDEO_ATTRS__", videoAttrs,
			"__CONFIG_JSON__", cfgJSON,
		).Replace(playerHTMLTemplate)
		_, _ = io.WriteString(w, page)
	})

	mux.HandleFunc("/media", func(w http.ResponseWriter, r *http.Request) {
		st := app.GetState()
		if st == nil {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(st.mediaPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", st.mediaMime)
		http.ServeContent(w, r, filepath.Base(st.mediaPath), fi.ModTime(), f)
	})

	mux.HandleFunc("/image/", func(w http.ResponseWriter, r *http.Request) {
		st := app.GetState()
		if st == nil || st.mediaKind != "image" {
			http.NotFound(w, r)
			return
		}
		idxStr := strings.TrimPrefix(r.URL.Path, "/image/")
		idx, err := strconv.Atoi(idxStr)
		if err != nil {
			http.Error(w, "bad index", http.StatusBadRequest)
			return
		}
		imgPath, imgMime, ok := st.GetImagePath(idx)
		if !ok {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(imgPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", imgMime)
		w.Header().Set("Cache-Control", "private, max-age=3600")
		http.ServeContent(w, r, filepath.Base(imgPath), fi.ModTime(), f)
	})

	mux.HandleFunc("/frame", func(w http.ResponseWriter, r *http.Request) {
		st := app.GetState()
		if st == nil || !st.hasVideo || st.isAudio || st.mediaKind == "image" {
			http.NotFound(w, r)
			return
		}

		q := r.URL.Query()
		t, _ := strconv.ParseFloat(q.Get("t"), 64)
		if math.IsNaN(t) || math.IsInf(t, 0) || t < 0 {
			t = 0
		}
		if st.duration > 0.25 && t > st.duration-0.1 {
			t = st.duration - 0.1
		}
		fastMode := q.Get("fast") == "1"

		rate := previewFrameRate(st.duration)
		bucket := int64(math.Round(t * rate))
		seekT := float64(bucket) / rate
		cacheKey := bucket
		if fastMode {
			cacheKey = -(bucket + 1)
		}
		if cached, ok := st.GetCachedFrame(cacheKey); ok {
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Cache-Control", "private, max-age=300")
			w.Header().Set("X-Frame-Time", fmt.Sprintf("%.3f", cached.pts))
			_, _ = w.Write(cached.data)
			return
		}
		if r.Context().Err() != nil {
			return
		}

		var (
			out []byte
			pts float64
			err error
		)
		// Fast path: persistent in-process C/FFmpeg VAAPI scrubber (~10-20ms at crisp 1080p!)
		if out, pts, err = st.ExtractNativeFrame(seekT, fastMode); err != nil || len(out) == 0 {
			ffmpegPath, lpErr := lookPathCached("ffmpeg")
			if lpErr != nil {
				http.Error(w, "ffmpeg not found", http.StatusServiceUnavailable)
				return
			}
			timeout := 8 * time.Second
			if fastMode {
				timeout = 4 * time.Second
			}
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()

			out, pts, err = extractPreviewFrame(ctx, ffmpegPath, st, seekT, fastMode)
			if err != nil || len(out) == 0 {
				if ctx.Err() != nil {
					return
				}
				http.NotFound(w, r)
				return
			}
		}

		st.PutCachedFrame(cacheKey, out, pts)
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.Header().Set("X-Frame-Time", fmt.Sprintf("%.3f", pts))
		_, _ = w.Write(out)
	})

	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		st := app.GetState()
		if st == nil {
			http.NotFound(w, r)
			return
		}
		ffmpegPath, err := lookPathCached("ffmpeg")
		if err != nil {
			http.Error(w, "ffmpeg not found", http.StatusServiceUnavailable)
			return
		}

		q := r.URL.Query()
		startT, _ := strconv.ParseFloat(q.Get("t"), 64)
		if startT < 0 {
			startT = 0
		}
		sid, _ := strconv.Atoi(q.Get("sid"))

		var audioIdx *int
		if len(st.audioTracks) > 0 {
			reqAudio := 0
			if st.initialAudioIdx != nil {
				reqAudio = *st.initialAudioIdx
			}
			if aStr := q.Get("audio"); aStr != "" {
				if parsed, err := strconv.Atoi(aStr); err == nil {
					reqAudio = parsed
				}
			}
			chosen := st.audioTracks[0].Index
			for _, t := range st.audioTracks {
				if t.Index == reqAudio {
					chosen = t.Index
					break
				}
			}
			audioIdx = &chosen
		}

		tc := st.getTranscodeSnapshot()
		args := []string{"-hide_banner", "-loglevel", "error", "-probesize", "262144", "-analyzeduration", "200000"}
		if st.hasVideo && !tc.canCopyVideo && tc.vaapiDevice != "" {
			args = append(args,
				"-init_hw_device", "vaapi=va:"+tc.vaapiDevice,
				"-filter_hw_device", "va",
			)
			if tc.useVaapiHwdec {
				args = append(args,
					"-hwaccel", "vaapi",
					"-hwaccel_device", "va",
					"-hwaccel_output_format", "vaapi",
				)
			}
		}
		if startT > 0.001 {
			args = append(args, "-ss", fmt.Sprintf("%.3f", startT))
		}
		args = append(args, "-i", st.mediaPath)

		if st.hasVideo {
			args = append(args, "-map", fmt.Sprintf("0:v:%d", st.videoStreamIdx))
		}
		if audioIdx != nil {
			args = append(args, "-map", fmt.Sprintf("0:a:%d", *audioIdx))
		}
		args = append(args, "-sn", "-dn")

		if st.hasVideo {
			if tc.canCopyVideo {
				args = append(args, "-c:v", "copy")
			} else if tc.vaapiDevice != "" {
				vf := "format=nv12,hwupload,scale_vaapi=w=trunc(iw/2)*2:h=trunc(ih/2)*2:format=nv12"
				if tc.useVaapiHwdec {
					vf = "format=nv12|vaapi,hwupload,scale_vaapi=w=trunc(iw/2)*2:h=trunc(ih/2)*2:format=nv12"
				}
				args = append(args, "-vf", vf, "-c:v", "h264_vaapi")
				if tc.vaapiLowPower {
					args = append(args, "-low_power", "1")
				}
				args = append(args, "-bf", "0", "-qp", "22", "-g", "60")
			} else {
				args = append(args,
					"-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2",
					"-c:v", "libx264", "-preset", "ultrafast", "-crf", "22",
					"-pix_fmt", "yuv420p", "-g", "60",
				)
			}
		}

		if audioIdx != nil {
			trackCh := 2
			for _, t := range st.audioTracks {
				if t.Index == *audioIdx && t.Channels > 0 {
					trackCh = t.Channels
					break
				}
			}
			args = append(args, buildAudioEncodeArgs(trackCh, "aac")...)
		} else {
			args = append(args, "-an")
		}

		args = append(args,
			"-f", "mp4",
			"-movflags", "frag_keyframe+empty_moov+default_base_moof",
			"-frag_duration", "400000",
			"pipe:1",
		)

		ctx, cancel := context.WithCancel(r.Context())
		cid := st.registerCancel(cancel, "video", sid)
		defer st.unregisterCancel(cid, "video", sid)
		defer cancel()

		cmd := exec.CommandContext(ctx, ffmpegPath, args...)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			http.Error(w, "stream error", http.StatusInternalServerError)
			return
		}
		if err := cmd.Start(); err != nil {
			http.Error(w, "ffmpeg start failed", http.StatusInternalServerError)
			return
		}
		defer func() {
			_ = stdout.Close()
			cancel()
			_ = cmd.Wait()
		}()

		ctype := "audio/mp4"
		if st.hasVideo {
			ctype = "video/mp4"
		}
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Cache-Control", "no-store")
		flusher, _ := w.(http.Flusher)
		buf := make([]byte, 64*1024)
		_, _ = io.CopyBuffer(flushWriter{w: w, f: flusher}, stdout, buf)
	})

	mux.HandleFunc("/audio/", func(w http.ResponseWriter, r *http.Request) {
		st := app.GetState()
		if st == nil {
			http.NotFound(w, r)
			return
		}
		ffmpegPath, err := lookPathCached("ffmpeg")
		if err != nil {
			http.Error(w, "ffmpeg not found", http.StatusServiceUnavailable)
			return
		}
		idxStr := strings.TrimPrefix(r.URL.Path, "/audio/")
		idx, err := strconv.Atoi(idxStr)
		if err != nil {
			http.Error(w, "bad index", http.StatusBadRequest)
			return
		}
		var track *AudioTrack
		for i := range st.audioTracks {
			if st.audioTracks[i].Index == idx {
				track = &st.audioTracks[i]
				break
			}
		}
		if track == nil {
			http.NotFound(w, r)
			return
		}

		q := r.URL.Query()
		startT, _ := strconv.ParseFloat(q.Get("t"), 64)
		if startT < 0 {
			startT = 0
		}
		sid, _ := strconv.Atoi(q.Get("sid"))

		args := []string{"-hide_banner", "-loglevel", "error"}
		if startT > 0.001 {
			args = append(args, "-ss", fmt.Sprintf("%.3f", startT))
		}
		args = append(args,
			"-i", st.mediaPath,
			"-map", fmt.Sprintf("0:a:%d", idx),
			"-vn", "-sn", "-dn",
		)
		args = append(args, buildAudioEncodeArgs(track.Channels, "libopus")...)
		args = append(args,
			"-f", "webm",
			"-cluster_time_limit", "200",
			"-flush_packets", "1",
			"pipe:1",
		)

		ctx, cancel := context.WithCancel(r.Context())
		cid := st.registerCancel(cancel, "audio", sid)
		defer st.unregisterCancel(cid, "audio", sid)
		defer cancel()

		cmd := exec.CommandContext(ctx, ffmpegPath, args...)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			http.Error(w, "audio pipe error", http.StatusInternalServerError)
			return
		}
		if err := cmd.Start(); err != nil {
			http.Error(w, "ffmpeg start failed", http.StatusInternalServerError)
			return
		}
		defer func() {
			_ = stdout.Close()
			cancel()
			_ = cmd.Wait()
		}()

		w.Header().Set("Content-Type", "audio/webm")
		w.Header().Set("Cache-Control", "no-store")
		flusher, _ := w.(http.Flusher)
		buf := make([]byte, 32*1024)
		_, _ = io.CopyBuffer(flushWriter{w: w, f: flusher}, stdout, buf)
	})

	mux.HandleFunc("/subtitle/pick", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		res := app.PromptAndLoadSubtitle(r.Context())
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(res)
	})

	mux.HandleFunc("/subtitle/upload", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		st := app.GetState()
		if st == nil {
			http.NotFound(w, r)
			return
		}
		name := r.URL.Query().Get("name")
		if name == "" {
			name = "legenda.srt"
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 20*1024*1024+1))
		if err != nil || len(raw) == 0 || len(raw) > 20*1024*1024 {
			http.Error(w, "Tamanho invalido", http.StatusBadRequest)
			return
		}
		sub, err := st.AddUploadedSubtitle(name, raw)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(sub)
	})

	mux.HandleFunc("/subtitle/", func(w http.ResponseWriter, r *http.Request) {
		st := app.GetState()
		if st == nil {
			http.NotFound(w, r)
			return
		}
		sidStr := strings.TrimPrefix(r.URL.Path, "/subtitle/")
		sid, err := strconv.Atoi(sidStr)
		if err != nil {
			http.Error(w, "bad id", http.StatusBadRequest)
			return
		}
		offset, _ := strconv.ParseFloat(r.URL.Query().Get("offset"), 64)
		if offset < 0 {
			offset = 0
		}

		vttPath := st.GetSubtitleVttPath(sid)
		body := "WEBVTT\n\n"
		if vttPath != "" {
			if raw, err := os.ReadFile(vttPath); err == nil {
				text := string(raw)
				if offset > 0.001 {
					text = shiftVttTimestamps(text, offset)
				}
				body = text
			}
		}

		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, body)
	})

	mux.HandleFunc("/state", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		st := app.GetState()
		if st == nil || st.stateStore == nil || st.mediaKind == "image" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 64*1024))
		if err != nil || len(raw) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var payload StateUpdatePayload
		if json.Unmarshal(raw, &payload) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		st.stateStore.UpdatePlayback(st.fileKey, payload)
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/fallback-transcode", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		st := app.GetState()
		if st == nil {
			http.NotFound(w, r)
			return
		}
		ok, badge, dur := st.EnableFallbackTranscode()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             ok,
			"transcodeBadge": badge,
			"duration":       dur,
		})
	})

	mux.HandleFunc("/open", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		res := app.PromptAndOpen(r.Context())
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(res)
	})

	mux.HandleFunc("/open-folder", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		res := app.PromptAndOpenFolder(r.Context())
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(res)
	})

	mux.HandleFunc("/dialog/cancel", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		app.CancelDialog()
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		if lc == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !lc.ClientConnected() {
			http.Error(w, "session closed", http.StatusGone)
			return
		}
		defer lc.ClientDisconnected()

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Connection", "keep-alive")
		_, _ = io.WriteString(w, ": ok\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-lc.Done():
		}
	})

	return mux
}
