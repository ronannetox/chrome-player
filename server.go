package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

	initDone chan struct{}
	dialogMu sync.Mutex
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
		oldState.Cleanup()
	}
	if a.stateStore != nil {
		a.stateStore.SaveLastDir(filepath.Dir(absPath))
	}
	return newState
}

func (a *AppContext) PromptAndOpen() map[string]any {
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

	chosen := pickMediaFile(initialDir)
	if chosen == "" {
		return map[string]any{"ok": false, "cancelled": true}
	}
	if !isMediaExt(filepath.Ext(chosen)) {
		return map[string]any{"ok": false, "error": "Selecione um arquivo de vídeo ou áudio válido."}
	}
	newState := a.OpenFile(chosen, nil)
	return map[string]any{"ok": true, "config": newState.FrontendConfig()}
}

func (a *AppContext) PromptAndLoadSubtitle() map[string]any {
	st := a.GetState()
	if st == nil {
		return map[string]any{"ok": false, "error": "Nenhum vídeo carregado."}
	}
	if !a.dialogMu.TryLock() {
		return map[string]any{"ok": false, "busy": true}
	}
	defer a.dialogMu.Unlock()

	chosen, hasPicker := pickSubtitleFile(filepath.Dir(st.mediaPath))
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
	if st := a.GetState(); st != nil {
		st.Cleanup()
	}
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

func makeHandler(app *AppContext) http.Handler {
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
			if !cfg.TranscodeMode {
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

	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		st := app.GetState()
		if st == nil {
			http.NotFound(w, r)
			return
		}
		ffmpegPath, err := exec.LookPath("ffmpeg")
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

		args := []string{"-hide_banner", "-loglevel", "error"}
		if st.hasVideo && !st.canCopyVideo && st.vaapiDevice != "" {
			args = append(args,
				"-init_hw_device", "vaapi=va:"+st.vaapiDevice,
				"-filter_hw_device", "va",
			)
			if st.useVaapiHwdec {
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
			args = append(args, "-map", "0:v:0")
		}
		if audioIdx != nil {
			args = append(args, "-map", fmt.Sprintf("0:a:%d", *audioIdx))
		}
		args = append(args, "-sn", "-dn")

		if st.hasVideo {
			if st.canCopyVideo {
				args = append(args, "-c:v", "copy")
			} else if st.vaapiDevice != "" {
				vf := "format=nv12,hwupload,scale_vaapi=w=trunc(iw/2)*2:h=trunc(ih/2)*2:format=nv12"
				if st.useVaapiHwdec {
					vf = "format=nv12|vaapi,hwupload,scale_vaapi=w=trunc(iw/2)*2:h=trunc(ih/2)*2:format=nv12"
				}
				args = append(args, "-vf", vf, "-c:v", "h264_vaapi")
				if st.vaapiLowPower {
					args = append(args, "-low_power", "1")
				}
				args = append(args, "-qp", "22", "-g", "60")
			} else {
				args = append(args,
					"-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2",
					"-c:v", "libx264", "-preset", "ultrafast", "-crf", "22",
					"-pix_fmt", "yuv420p", "-g", "60",
				)
			}
		}

		if audioIdx != nil {
			outCh := "2"
			for _, t := range st.audioTracks {
				if t.Index == *audioIdx && t.Channels == 1 {
					outCh = "1"
					break
				}
			}
			args = append(args, "-ac", outCh, "-c:a", "aac", "-b:a", "192k")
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
		ffmpegPath, err := exec.LookPath("ffmpeg")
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

		outCh := "2"
		if track.Channels == 1 {
			outCh = "1"
		}
		args := []string{"-hide_banner", "-loglevel", "error"}
		if startT > 0.001 {
			args = append(args, "-ss", fmt.Sprintf("%.3f", startT))
		}
		args = append(args,
			"-i", st.mediaPath,
			"-map", fmt.Sprintf("0:a:%d", idx),
			"-vn", "-sn", "-dn",
			"-ac", outCh,
			"-c:a", "libopus", "-b:a", "160k",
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
		res := app.PromptAndLoadSubtitle()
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
		if st == nil || st.stateStore == nil {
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

	mux.HandleFunc("/open", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		res := app.PromptAndOpen()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(res)
	})

	return mux
}
