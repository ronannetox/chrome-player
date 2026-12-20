package main

import (
	"bytes"
	"encoding/json"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFullEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	workRoot := filepath.Join(tmp, "work")
	_ = os.MkdirAll(workRoot, 0o755)
	store := NewStateStore(cfgDir)

	// 1. Empty screen test
	app := NewAppContext(workRoot, store, true)
	app.MarkInitDone()
	ts := httptest.NewServer(makeHandler(app))
	defer ts.Close()
	defer app.Cleanup()

	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(bodyBytes), "Abrir arquivo") {
		t.Fatalf("expected empty screen with Abrir arquivo")
	}
	if !strings.Contains(string(bodyBytes), `"window":{"width":1024,"height":768,"center":true}`) {
		t.Fatalf("expected default centered window config in standalone rendered page")
	}

	// 2. Dual-audio MKV + embedded SRT + external CP1252 pt-BR.srt
	mkv := filepath.Join(tmp, "Filme.2025.mkv")
	embSrt := filepath.Join(tmp, "emb.srt")
	extSrt := filepath.Join(tmp, "Filme.2025.pt-BR.srt")
	_ = os.WriteFile(embSrt, []byte("1\n00:00:00,500 --> 00:00:02,000\nLegenda embutida!\n"), 0o600)
	// CP1252 bytes for "Ação e emoção!" -> ç=0xe7, ã=0xe3
	cp1252Bytes := []byte("1\r\n00:00:00,500 --> 00:00:02,500\r\nA\xe7\xe3o e emo\xe7\xe3o!\r\n")
	_ = os.WriteFile(extSrt, cp1252Bytes, 0o600)

	cmd := exec.Command(
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=5:size=320x240:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=5",
		"-f", "lavfi", "-i", "sine=frequency=880:duration=5",
		"-i", embSrt,
		"-map", "0:v", "-map", "1:a", "-map", "2:a", "-map", "3:s",
		"-c:v", "libx264", "-preset", "ultrafast",
		"-c:a:0", "aac", "-c:a:1", "ac3",
		"-c:s", "srt",
		"-metadata:s:a:0", "language=por", "-metadata:s:a:0", "title=Dublado",
		"-metadata:s:a:1", "language=eng", "-metadata:s:a:1", "title=Original",
		"-metadata:s:s:0", "language=por",
		"-disposition:a:0", "default",
		mkv,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg mkv failed: %v %s", err, out)
	}

	st := app.OpenFile(mkv, nil)
	cfg := st.FrontendConfig()
	if cfg.TranscodeMode {
		t.Fatalf("expected native mode for h264 mkv")
	}
	if len(cfg.AudioTracks) != 2 {
		t.Fatalf("expected 2 audio tracks, got %d", len(cfg.AudioTracks))
	}
	if cfg.NativeAudioIdx == nil || *cfg.NativeAudioIdx != 0 {
		t.Fatalf("expected nativeAudioIdx=0")
	}
	if len(cfg.SubtitleTracks) != 2 {
		t.Fatalf("expected 2 subtitle tracks, got %d", len(cfg.SubtitleTracks))
	}

	// GET / returns player page
	resp, err = http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(bodyBytes), "Português — Dublado") || !strings.Contains(string(bodyBytes), "resume-banner") {
		t.Fatalf("missing expected player content")
	}

	// GET /media with Range
	req, _ := http.NewRequest("GET", ts.URL+"/media", nil)
	req.Header.Set("Range", "bytes=0-1023")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rangeBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || len(rangeBytes) != 1024 {
		t.Fatalf("expected 206 with 1024 bytes, got %d (%d bytes)", resp.StatusCode, len(rangeBytes))
	}

	// GET /subtitle/0 and /subtitle/1 (CP1252 decoded to UTF-8!)
	for _, sub := range cfg.SubtitleTracks {
		r, err := http.Get(ts.URL + sub.URL)
		if err != nil {
			t.Fatal(err)
		}
		vtt, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if !strings.HasPrefix(string(vtt), "WEBVTT") {
			t.Fatalf("bad vtt for %s: %q", sub.URL, string(vtt))
		}
		if sub.Source == "external" && !strings.Contains(string(vtt), "Ação e emoção!") {
			t.Fatalf("cp1252 decode failed: %q", string(vtt))
		}
	}

	// POST /subtitle/upload with CP1252 SRT
	upResp, err := http.Post(ts.URL+"/subtitle/upload?name=manual.es.srt", "application/octet-stream", bytes.NewReader([]byte("1\n00:00:00,100 --> 00:00:02,000\nCaf\xe9!\n")))
	if err != nil || upResp.StatusCode != 200 {
		t.Fatalf("upload failed: %v %v", err, upResp)
	}
	var upSub SubtitleTrack
	if err := json.NewDecoder(upResp.Body).Decode(&upSub); err != nil {
		t.Fatal(err)
	}
	upResp.Body.Close()
	rUp, _ := http.Get(ts.URL + upSub.URL)
	upVtt, _ := io.ReadAll(rUp.Body)
	rUp.Body.Close()
	if !strings.Contains(string(upVtt), "Café!") {
		t.Fatalf("uploaded VTT decode failed: %q", string(upVtt))
	}

	// Test native disk subtitle loading (used by /subtitle/pick)
	diskSrt := filepath.Join(tmp, "picked.pt.srt")
	_ = os.WriteFile(diskSrt, []byte("1\n00:00:00,200 --> 00:00:01,800\nLegenda escolhida!\n"), 0o600)
	pickedSub, err := st.AddSubtitleFromFile(diskSrt)
	if err != nil {
		t.Fatalf("AddSubtitleFromFile failed: %v", err)
	}
	rPick, _ := http.Get(ts.URL + pickedSub.URL)
	pickVtt, _ := io.ReadAll(rPick.Body)
	rPick.Body.Close()
	if !strings.Contains(string(pickVtt), "Legenda escolhida!") {
		t.Fatalf("picked VTT failed: %q", string(pickVtt))
	}

	// GET /audio/1 (AC3 -> WebM Opus)
	rAud, err := http.Get(ts.URL + "/audio/1?t=1.0&sid=1")
	if err != nil {
		t.Fatal(err)
	}
	audBytes, _ := io.ReadAll(rAud.Body)
	rAud.Body.Close()
	if len(audBytes) < 1000 || !bytes.HasPrefix(audBytes, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		t.Fatalf("expected WebM Opus stream, got %d bytes", len(audBytes))
	}

	// POST /state -> persist & verify resume on reopen
	stateBody := `{"position":3.2,"duration":5.0,"volume":0.7,"muted":false,"audioIdx":1,"subKey":"embedded:0","ended":false}`
	rSt, err := http.Post(ts.URL+"/state", "application/json", strings.NewReader(stateBody))
	if err != nil || rSt.StatusCode != 204 {
		t.Fatalf("POST /state failed: %v %v", err, rSt)
	}
	rSt.Body.Close()

	// Note: 3.2 on 5.0s video is within 2s of end -> let's test 45s on 100s video directly
	stateBody2 := `{"position":45.5,"duration":100.0,"volume":0.7,"muted":false,"audioIdx":1,"subKey":"embedded:0","ended":false}`
	rSt2, _ := http.Post(ts.URL+"/state", "application/json", strings.NewReader(stateBody2))
	rSt2.Body.Close()

	// Reopen and verify volume/audioIdx/subKey restored
	st2 := app.OpenFile(mkv, nil)
	cfg2 := st2.FrontendConfig()
	if cfg2.SavedVolume != 0.7 || cfg2.InitialAudioIdx == nil || *cfg2.InitialAudioIdx != 1 {
		t.Fatalf("state restore mismatch: vol=%v audio=%v", cfg2.SavedVolume, cfg2.InitialAudioIdx)
	}

	// 3. WMV -> GPU VAAPI transcode + shifted VTT
	wmv := filepath.Join(tmp, "Clip.wmv")
	wmvSrt := filepath.Join(tmp, "Clip.srt")
	_ = os.WriteFile(wmvSrt, []byte("1\n00:00:00,500 --> 00:00:01,500\nOld\n\n2\n00:00:02,000 --> 00:00:04,500\nKeep\n"), 0o600)
	cmdWmv := exec.Command(
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=duration=5:size=640x360:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=5",
		"-c:v", "wmv2", "-b:v", "1M", "-c:a", "wmav2", wmv,
	)
	if out, err := cmdWmv.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg wmv failed: %v %s", err, out)
	}

	stWmv := app.OpenFile(wmv, nil)
	cfgWmv := stWmv.FrontendConfig()
	if !cfgWmv.TranscodeMode || cfgWmv.TranscodeBadge != "GPU VAAPI" {
		t.Fatalf("expected GPU VAAPI for wmv, got mode=%v badge=%q", cfgWmv.TranscodeMode, cfgWmv.TranscodeBadge)
	}

	rStr, err := http.Get(ts.URL + "/stream?t=2.0&audio=0&sid=1")
	if err != nil {
		t.Fatal(err)
	}
	mp4Bytes, _ := io.ReadAll(rStr.Body)
	rStr.Body.Close()
	if !bytes.Contains(mp4Bytes[:min(64, len(mp4Bytes))], []byte("ftyp")) || !bytes.Contains(mp4Bytes, []byte("moof")) {
		t.Fatalf("expected fragmented MP4 stream, got %d bytes", len(mp4Bytes))
	}

	rSub, _ := http.Get(ts.URL + "/subtitle/0?offset=2.0")
	shiftedVtt, _ := io.ReadAll(rSub.Body)
	rSub.Body.Close()
	if strings.Contains(string(shiftedVtt), "Old") || !strings.Contains(string(shiftedVtt), "00:00:00.000 --> 00:00:02.500") {
		t.Fatalf("bad shifted VTT: %q", string(shiftedVtt))
	}

	// Verify VAAPI result was cached in state.json
	ps := store.Load()
	if !ps.Global.VaapiChecked || ps.Global.VaapiDevice == "" || !ps.Global.VaapiLowPower {
		t.Fatalf("expected VAAPI cached in state.json, got %+v", ps.Global)
	}
}

func probeAudioStreamInfo(t *testing.T, data []byte, ext string) (codec string, channels int, layout string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "probe"+ext)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(
		"ffprobe", "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=codec_name,channels,channel_layout",
		"-of", "json", p,
	).Output()
	if err != nil {
		t.Fatalf("ffprobe failed: %v", err)
	}
	var parsed struct {
		Streams []struct {
			CodecName     string `json:"codec_name"`
			Channels      int    `json:"channels"`
			ChannelLayout string `json:"channel_layout"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil || len(parsed.Streams) == 0 {
		t.Fatalf("bad ffprobe output: %s", out)
	}
	return parsed.Streams[0].CodecName, parsed.Streams[0].Channels, parsed.Streams[0].ChannelLayout
}

func TestAudioFormatsAndSurround51And71(t *testing.T) {
	tmp := t.TempDir()
	store := NewStateStore(filepath.Join(tmp, "cfg"))
	workRoot := filepath.Join(tmp, "work")
	_ = os.MkdirAll(workRoot, 0o755)
	app := NewAppContext(workRoot, store, true)
	app.MarkInitDone()
	ts := httptest.NewServer(makeHandler(app))
	defer ts.Close()
	defer app.Cleanup()

	// Verify newly added and core extensions are accepted by picker validator
	for _, ext := range []string{
		".flac", ".m4a", ".ogg", ".aiff", ".alac", ".ape", ".wv",
		".ac3", ".eac3", ".dts", ".amr", ".caf", ".dsf", ".mts", ".3g2", ".mxf",
	} {
		if !isMediaExt(ext) {
			t.Fatalf("expected %s to be accepted by isMediaExt", ext)
		}
	}

	// 1. Native FLAC (7.1), native M4A (AAC), native OGG (Vorbis)
	flac71 := filepath.Join(tmp, "song71.flac")
	if out, err := exec.Command(
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-af", "pan=7.1|FL=c0|FR=c0|FC=c0|LFE=c0|BL=c0|BR=c0|SL=c0|SR=c0",
		"-c:a", "flac", flac71,
	).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg flac 7.1 failed: %v %s", err, out)
	}
	stFlac := app.OpenFile(flac71, nil)
	cfgFlac := stFlac.FrontendConfig()
	if !cfgFlac.IsAudio || cfgFlac.TranscodeMode {
		t.Fatalf("expected native audio for flac, got isAudio=%v transcode=%v", cfgFlac.IsAudio, cfgFlac.TranscodeMode)
	}
	if len(cfgFlac.AudioTracks) != 1 || cfgFlac.AudioTracks[0].Channels != 8 || !strings.Contains(cfgFlac.AudioTracks[0].Meta, "7.1") {
		t.Fatalf("expected 7.1 FLAC track, got %+v", cfgFlac.AudioTracks)
	}

	m4aAac := filepath.Join(tmp, "track.m4a")
	if out, err := exec.Command(
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:a", "aac", m4aAac,
	).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg m4a aac failed: %v %s", err, out)
	}
	cfgM4aAac := app.OpenFile(m4aAac, nil).FrontendConfig()
	if !cfgM4aAac.IsAudio || cfgM4aAac.TranscodeMode {
		t.Fatalf("expected native audio for m4a AAC, got isAudio=%v transcode=%v", cfgM4aAac.IsAudio, cfgM4aAac.TranscodeMode)
	}

	oggVorbis := filepath.Join(tmp, "track.ogg")
	if out, err := exec.Command(
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:a", "libvorbis", oggVorbis,
	).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg ogg vorbis failed: %v %s", err, out)
	}
	cfgOgg := app.OpenFile(oggVorbis, nil).FrontendConfig()
	if !cfgOgg.IsAudio || cfgOgg.TranscodeMode {
		t.Fatalf("expected native audio for ogg vorbis, got isAudio=%v transcode=%v", cfgOgg.IsAudio, cfgOgg.TranscodeMode)
	}

	// 2. Non-native codec inside native container: .m4a ALAC 5.1 -> must enter transcodeMode and keep 5.1!
	m4aAlac51 := filepath.Join(tmp, "lossless51.m4a")
	if out, err := exec.Command(
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-af", "pan=5.1(side)|FL=c0|FR=c0|FC=c0|LFE=c0|SL=c0|SR=c0",
		"-c:a", "alac", m4aAlac51,
	).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg m4a alac 5.1 failed: %v %s", err, out)
	}
	cfgAlac := app.OpenFile(m4aAlac51, nil).FrontendConfig()
	if !cfgAlac.IsAudio || !cfgAlac.TranscodeMode || cfgAlac.TranscodeBadge != "ÁUDIO" {
		t.Fatalf("expected transcode ÁUDIO for m4a ALAC, got isAudio=%v transcode=%v badge=%q", cfgAlac.IsAudio, cfgAlac.TranscodeMode, cfgAlac.TranscodeBadge)
	}
	respAlac, err := http.Get(ts.URL + "/stream?t=0&audio=0&sid=1")
	if err != nil {
		t.Fatal(err)
	}
	alacStream, _ := io.ReadAll(respAlac.Body)
	respAlac.Body.Close()
	codec, ch, layout := probeAudioStreamInfo(t, alacStream, ".mp4")
	if codec != "aac" || ch != 6 || layout != "5.1" {
		t.Fatalf("expected 5.1 AAC from /stream for ALAC 5.1, got codec=%s ch=%d layout=%s", codec, ch, layout)
	}

	// 3. OGG containing FLAC -> must transcode to ÁUDIO
	oggFlac := filepath.Join(tmp, "flac_in_ogg.ogg")
	if out, err := exec.Command(
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:a", "flac", oggFlac,
	).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg ogg flac failed: %v %s", err, out)
	}
	cfgOggFlac := app.OpenFile(oggFlac, nil).FrontendConfig()
	if !cfgOggFlac.TranscodeMode || cfgOggFlac.TranscodeBadge != "ÁUDIO" {
		t.Fatalf("expected transcode ÁUDIO for ogg flac, got mode=%v badge=%q", cfgOggFlac.TranscodeMode, cfgOggFlac.TranscodeBadge)
	}

	// 4. MKV with 5.1 AC-3 (5.1(side)) + 7.1 FLAC -> verify /audio/0 (5.1 Opus) and /audio/1 (7.1 Opus)
	mkvSurround := filepath.Join(tmp, "surround.mkv")
	if out, err := exec.Command(
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=320x240:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-f", "lavfi", "-i", "sine=frequency=660:duration=2",
		"-filter_complex",
		"[1:a]pan=5.1(side)|FL=c0|FR=c0|FC=c0|LFE=c0|SL=c0|SR=c0[a51];[2:a]pan=7.1|FL=c0|FR=c0|FC=c0|LFE=c0|BL=c0|BR=c0|SL=c0|SR=c0[a71]",
		"-map", "0:v", "-map", "[a51]", "-map", "[a71]",
		"-c:v", "libx264", "-preset", "ultrafast",
		"-c:a:0", "ac3", "-c:a:1", "flac",
		mkvSurround,
	).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg surround mkv failed: %v %s", err, out)
	}
	cfgSur := app.OpenFile(mkvSurround, nil).FrontendConfig()
	if cfgSur.TranscodeMode {
		t.Fatalf("expected native video mode for h264 surround mkv")
	}
	if len(cfgSur.AudioTracks) != 2 || cfgSur.AudioTracks[0].Channels != 6 || cfgSur.AudioTracks[1].Channels != 8 {
		t.Fatalf("expected 5.1 and 7.1 tracks, got %+v", cfgSur.AudioTracks)
	}

	r51, err := http.Get(ts.URL + "/audio/0?t=0&sid=1")
	if err != nil {
		t.Fatal(err)
	}
	b51, _ := io.ReadAll(r51.Body)
	r51.Body.Close()
	c51, ch51, lay51 := probeAudioStreamInfo(t, b51, ".webm")
	if c51 != "opus" || ch51 != 6 || lay51 != "5.1" {
		t.Fatalf("expected 5.1 Opus from /audio/0, got codec=%s ch=%d layout=%s", c51, ch51, lay51)
	}

	r71, err := http.Get(ts.URL + "/audio/1?t=0&sid=2")
	if err != nil {
		t.Fatal(err)
	}
	b71, _ := io.ReadAll(r71.Body)
	r71.Body.Close()
	c71, ch71, lay71 := probeAudioStreamInfo(t, b71, ".webm")
	if c71 != "opus" || ch71 != 8 || lay71 != "7.1" {
		t.Fatalf("expected 7.1 Opus from /audio/1, got codec=%s ch=%d layout=%s", c71, ch71, lay71)
	}

	// 5. Fallback transcode endpoint switches native file to transcode mode and /stream outputs 7.1 AAC
	fbResp, err := http.Post(ts.URL+"/fallback-transcode", "application/json", nil)
	if err != nil || fbResp.StatusCode != 200 {
		t.Fatalf("fallback-transcode failed: %v %v", err, fbResp)
	}
	var fbData struct {
		OK             bool    `json:"ok"`
		TranscodeBadge string  `json:"transcodeBadge"`
		Duration       float64 `json:"duration"`
	}
	if err := json.NewDecoder(fbResp.Body).Decode(&fbData); err != nil {
		t.Fatal(err)
	}
	fbResp.Body.Close()
	if !fbData.OK || fbData.TranscodeBadge == "" {
		t.Fatalf("unexpected fallback-transcode payload: %+v", fbData)
	}
	rStr71, err := http.Get(ts.URL + "/stream?t=0&audio=1&sid=3")
	if err != nil {
		t.Fatal(err)
	}
	bStr71, _ := io.ReadAll(rStr71.Body)
	rStr71.Body.Close()
	cs71, chs71, lays71 := probeAudioStreamInfo(t, bStr71, ".mp4")
	if cs71 != "aac" || chs71 != 8 || lays71 != "7.1" {
		t.Fatalf("expected 7.1 AAC from fallback /stream, got codec=%s ch=%d layout=%s", cs71, chs71, lays71)
	}

	// 6. Theora .ogv should trigger transcode (Chrome dropped Theora)
	ogv := filepath.Join(tmp, "clip.ogv")
	if out, err := exec.Command(
		"ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=320x240:rate=24",
		"-c:v", "libtheora", ogv,
	).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg theora ogv failed: %v %s", err, out)
	}
	cfgOgv := app.OpenFile(ogv, nil).FrontendConfig()
	if !cfgOgv.TranscodeMode {
		t.Fatalf("expected transcodeMode=true for theora .ogv")
	}
}

func TestExtractMP4KeyframesMatchesFFprobe(t *testing.T) {
	tmp := t.TempDir()

	cases := []struct {
		name      string
		extraArgs []string
	}{
		{
			name:      "bframes_moov_at_end",
			extraArgs: []string{"-preset", "veryfast", "-bf", "3"},
		},
		{
			name:      "bframes_negative_ctts_faststart",
			extraArgs: []string{"-preset", "veryfast", "-bf", "3", "-movflags", "+faststart+negative_cts_offsets"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mp4Path := filepath.Join(tmp, tc.name+".mp4")
			args := []string{
				"-y", "-hide_banner", "-loglevel", "error",
				"-f", "lavfi", "-i", "testsrc2=duration=7:size=320x240:rate=24",
				"-c:v", "libx264",
			}
			args = append(args, tc.extraArgs...)
			args = append(args,
				"-g", "48", "-keyint_min", "48", "-sc_threshold", "0",
				"-pix_fmt", "yuv420p",
				mp4Path,
			)
			if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
				t.Fatalf("ffmpeg mp4 failed: %v %s", err, out)
			}

			got := extractMP4Keyframes(mp4Path, 0)
			if len(got) < 3 {
				t.Fatalf("expected >= 3 keyframes, got %v", got)
			}

			probeOut, err := exec.Command(
				"ffprobe", "-v", "error",
				"-select_streams", "v:0",
				"-skip_frame", "nokey",
				"-show_entries", "frame=pts_time",
				"-of", "csv=p=0",
				mp4Path,
			).Output()
			if err != nil {
				t.Fatalf("ffprobe keyframes failed: %v", err)
			}
			var want []float64
			for _, line := range strings.Split(strings.TrimSpace(string(probeOut)), "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				var parsed float64
				if ok, _ := parseFloatLine(line, &parsed); ok {
					want = append(want, parsed)
				}
			}

			if len(got) != len(want) {
				t.Fatalf("keyframe count mismatch: got %v, want %v", got, want)
			}
			for i := range want {
				diff := got[i] - want[i]
				if diff < 0 {
					diff = -diff
				}
				if diff > 0.005 {
					t.Fatalf("keyframe[%d] mismatch: got %.3f, want %.3f (all got=%v want=%v)", i, got[i], want[i], got, want)
				}
			}

			// Verify FrontendConfig exposes keyframes for native MP4
			store := NewStateStore(filepath.Join(tmp, "cfg_"+tc.name))
			workRoot := filepath.Join(tmp, "work_"+tc.name)
			_ = os.MkdirAll(workRoot, 0o755)
			app := NewAppContext(workRoot, store, true)
			defer app.Cleanup()
			cfg := app.OpenFile(mp4Path, nil).FrontendConfig()
			if cfg.TranscodeMode {
				t.Fatalf("expected native mode for h264 mp4")
			}
			if len(cfg.Keyframes) != len(want) {
				t.Fatalf("expected %d keyframes in FrontendConfig, got %v", len(want), cfg.Keyframes)
			}
		})
	}
}

func parseFloatLine(s string, out *float64) (bool, error) {
	var f float64
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		var err error
		if f, err = parseSimpleFloat(part); err == nil {
			*out = f
			return true, nil
		}
	}
	return false, nil
}

func parseSimpleFloat(s string) (float64, error) {
	var v float64
	err := json.Unmarshal([]byte(s), &v)
	return v, err
}

func TestBuildChromeArgs(t *testing.T) {
	bounds := computeWindowBounds(DefaultWindowConfig, &ScreenRect{Width: 1920, Height: 1080})
	args := buildChromeArgs(12345, "/tmp/profile", bounds, false)
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--app=http://127.0.0.1:12345/",
		"--user-data-dir=/tmp/profile",
		"--window-size=1024,768",
		"--window-position=448,156",
		"--password-store=basic",
		"--ozone-platform=x11",
		"Vulkan,VulkanFromANGLE,DefaultANGLEVulkan",
		"AcceleratedVideoDecodeLinuxGL,AcceleratedVideoDecodeLinuxZeroCopyGL",
		"--log-level=3",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in chrome args: %s", want, joined)
		}
	}
	if strings.Contains(joined, "--start-maximized") {
		t.Fatalf("did not expect --start-maximized in chrome args: %s", joined)
	}

	noPosArgs := strings.Join(buildChromeArgs(12345, "/tmp/profile", computeWindowBounds(DefaultWindowConfig, nil), false), " ")
	if !strings.Contains(noPosArgs, "--window-size=1024,768") || strings.Contains(noPosArgs, "--window-position=") {
		t.Fatalf("expected size without position when screen is unknown: %s", noPosArgs)
	}

	debugArgs := buildChromeArgs(12345, "/tmp/profile", bounds, true)
	for _, a := range debugArgs {
		if a == "--log-level=3" {
			t.Fatalf("did not expect --log-level=3 in debug mode")
		}
	}
}

func TestImagesGifAndSlideshow(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	workRoot := filepath.Join(tmp, "work")
	_ = os.MkdirAll(workRoot, 0o755)
	store := NewStateStore(cfgDir)
	app := NewAppContext(workRoot, store, true)
	app.MarkInitDone()
	ts := httptest.NewServer(makeHandler(app))
	defer ts.Close()
	defer app.Cleanup()

	for _, ext := range []string{".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".svg", ".avif"} {
		if !isMediaExt(ext) {
			t.Fatalf("expected %s to be accepted by isMediaExt", ext)
		}
	}
	if isMediaExt(".pdf") || isMediaExt(".PDF") {
		t.Fatalf("expected .pdf not to be accepted by isMediaExt")
	}
	if !isImageExt(".GIF") || isImageExt(".mp4") {
		t.Fatalf("isImageExt check failed")
	}

	// Create folder with images + GIF + non-image file to test natural ordering and filtering
	galleryDir := filepath.Join(tmp, "gallery")
	_ = os.MkdirAll(galleryDir, 0o755)
	img1 := filepath.Join(galleryDir, "img1.png")
	img2 := filepath.Join(galleryDir, "img2.gif")
	img10 := filepath.Join(galleryDir, "img10.jpg")
	hiddenImg := filepath.Join(galleryDir, ".hidden.png")
	readmeTxt := filepath.Join(galleryDir, "notes.txt")

	// Minimal valid headers/bytes
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	gifBytes := []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")
	jpgBytes := []byte{0xff, 0xd8, 0xff, 0xd9}
	_ = os.WriteFile(img1, pngBytes, 0o600)
	_ = os.WriteFile(img2, gifBytes, 0o600)
	_ = os.WriteFile(img10, jpgBytes, 0o600)
	_ = os.WriteFile(hiddenImg, pngBytes, 0o600)
	_ = os.WriteFile(readmeTxt, []byte("hello"), 0o600)

	// Pre-seed a stale playback position for img2.gif to verify GIF NEVER resumes
	pos := 12.5
	dur := 30.0
	realGif, _ := filepath.EvalSymlinks(img2)
	store.UpdatePlayback(realGif, StateUpdatePayload{Position: &pos, Duration: &dur})

	// 1. Open GIF directly
	stGif := app.OpenFile(img2, nil)
	cfgGif := stGif.FrontendConfig()
	if cfgGif.MediaKind != "image" || cfgGif.TranscodeMode || cfgGif.ResumePosition != 0 {
		t.Fatalf("unexpected GIF config: %+v", cfgGif)
	}
	if cfgGif.AutoSlideshow {
		t.Fatalf("expected AutoSlideshow=false when opening single GIF file")
	}
	if len(cfgGif.Images) != 3 {
		t.Fatalf("expected 3 gallery images, got %+v", cfgGif.Images)
	}
	// Verify natural ordering: img1.png, img2.gif, img10.jpg
	if cfgGif.Images[0].Name != "img1.png" || cfgGif.Images[1].Name != "img2.gif" || cfgGif.Images[2].Name != "img10.jpg" {
		t.Fatalf("unexpected natural sort order: %+v", cfgGif.Images)
	}
	if cfgGif.InitialImageIdx != 1 || !cfgGif.Images[1].IsGif || cfgGif.Images[0].IsGif {
		t.Fatalf("unexpected initial image idx or gif flag: idx=%d imgs=%+v", cfgGif.InitialImageIdx, cfgGif.Images)
	}

	// GET / should NOT attach src="/media" autoplay to <video>
	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(pageBytes), `<video id="v" src="/media"`) {
		t.Fatalf("video tag should not have src=/media for image mode")
	}

	// Serve each image via /image/{i}
	rImg1, err := http.Get(ts.URL + "/image/1")
	if err != nil {
		t.Fatal(err)
	}
	gotGif, _ := io.ReadAll(rImg1.Body)
	rImg1.Body.Close()
	if rImg1.StatusCode != 200 || rImg1.Header.Get("Content-Type") != "image/gif" || !bytes.Equal(gotGif, gifBytes) {
		t.Fatalf("unexpected /image/1 response: status=%d ct=%q len=%d", rImg1.StatusCode, rImg1.Header.Get("Content-Type"), len(gotGif))
	}
	if cc := rImg1.Header.Get("Cache-Control"); !strings.Contains(cc, "max-age=") {
		t.Fatalf("expected cacheable Cache-Control on /image/1, got %q", cc)
	}
	if !hasAnyImageInDir(galleryDir) {
		t.Fatalf("expected hasAnyImageInDir=true for galleryDir")
	}

	// POST /state must NOT save new state for GIF/image
	rSt, err := http.Post(ts.URL+"/state", "application/json", strings.NewReader(`{"position":99.0,"duration":200.0}`))
	if err != nil || rSt.StatusCode != 204 {
		t.Fatalf("POST /state failed: %v %v", err, rSt)
	}
	rSt.Body.Close()
	if saved := store.Load().Files[realGif]; saved.Position == 99.0 {
		t.Fatalf("expected /state to be ignored for GIF, but position was updated to 99.0")
	}

	// 2. Open folder directly -> automatic slideshow mode!
	stFolder, err := app.OpenFolder(galleryDir)
	if err != nil {
		t.Fatalf("OpenFolder failed: %v", err)
	}
	cfgFolder := stFolder.FrontendConfig()
	if cfgFolder.MediaKind != "image" || !cfgFolder.AutoSlideshow || cfgFolder.InitialImageIdx != 0 || len(cfgFolder.Images) != 3 {
		t.Fatalf("unexpected folder slideshow config: %+v", cfgFolder)
	}
	if cfgFolder.SlideshowInterval != 5 {
		t.Fatalf("expected default slideshow interval 5s, got %d", cfgFolder.SlideshowInterval)
	}

	// Empty folder returns error
	emptyDir := filepath.Join(tmp, "empty_folder")
	_ = os.MkdirAll(emptyDir, 0o755)
	if hasAnyImageInDir(emptyDir) {
		t.Fatalf("expected hasAnyImageInDir=false for emptyDir")
	}
	if _, err := app.OpenFolder(emptyDir); err == nil {
		t.Fatalf("expected error for folder without images")
	}
}

func TestScrubFrameEndpoint(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	tmp := t.TempDir()
	videoPath := filepath.Join(tmp, "scrub.mp4")
	cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=320x180:rate=25",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", videoPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to generate test video: %v\n%s", err, out)
	}

	workRoot := filepath.Join(tmp, "work")
	_ = os.MkdirAll(workRoot, 0o755)
	store := NewStateStore(filepath.Join(tmp, "cfg"))
	app := NewAppContext(workRoot, store, false)
	app.MarkInitDone()
	ts := httptest.NewServer(makeHandler(app))
	defer ts.Close()
	defer app.Cleanup()

	app.OpenFile(videoPath, nil)

	// Fetch frame at t=0.5s
	resp, err := http.Get(ts.URL + "/frame?t=0.50")
	if err != nil {
		t.Fatalf("GET /frame failed: %v", err)
	}
	jpeg1, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("unexpected /frame response: status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if len(jpeg1) < 2 || jpeg1[0] != 0xff || jpeg1[1] != 0xd8 {
		t.Fatalf("expected valid JPEG SOI header, got %d bytes", len(jpeg1))
	}
	if ft := resp.Header.Get("X-Frame-Time"); ft == "" {
		t.Fatalf("expected X-Frame-Time header on /frame response")
	}

	// Second request for the same bucket should hit cache and return identical bytes
	resp2, err := http.Get(ts.URL + "/frame?t=0.51")
	if err != nil {
		t.Fatalf("cached GET /frame failed: %v", err)
	}
	jpeg2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || !bytes.Equal(jpeg1, jpeg2) {
		t.Fatalf("expected cached /frame bytes to match")
	}

	// Fast keyframe mode (?fast=1) should also return a valid JPEG and X-Frame-Time
	respFast, err := http.Get(ts.URL + "/frame?t=1.20&fast=1")
	if err != nil {
		t.Fatalf("GET /frame?fast=1 failed: %v", err)
	}
	jpegFast, _ := io.ReadAll(respFast.Body)
	respFast.Body.Close()
	if respFast.StatusCode != http.StatusOK || len(jpegFast) < 2 || jpegFast[0] != 0xff || jpegFast[1] != 0xd8 {
		t.Fatalf("unexpected /frame?fast=1 response: status=%d len=%d", respFast.StatusCode, len(jpegFast))
	}
	if ft := respFast.Header.Get("X-Frame-Time"); ft == "" {
		t.Fatalf("expected X-Frame-Time header on /frame?fast=1 response")
	}

	// Audio-only file should return 404 on /frame
	audioPath := filepath.Join(tmp, "tone.mp3")
	cmdA := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1", audioPath,
	)
	if out, err := cmdA.CombinedOutput(); err != nil {
		t.Fatalf("failed to generate test audio: %v\n%s", err, out)
	}
	app.OpenFile(audioPath, nil)
	respA, err := http.Get(ts.URL + "/frame?t=0.25")
	if err != nil {
		t.Fatalf("GET /frame for audio failed: %v", err)
	}
	respA.Body.Close()
	if respA.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for audio-only /frame, got %d", respA.StatusCode)
	}
}

func TestNativeCGOScrubber4KVAAPI(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	tmp := t.TempDir()
	mkvPath := filepath.Join(tmp, "uhd10.mkv")
	cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=4:size=3840x2160:rate=24",
		"-pix_fmt", "yuv420p10le", "-c:v", "libx265", "-preset", "ultrafast", "-g", "24",
		mkvPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to generate 4K 10-bit HEVC test video: %v\n%s", err, out)
	}

	vaapiDev := findVaapiDevice()
	sc := newNativeScrubber(mkvPath, 0, vaapiDev, maxScrubPreviewWidth)
	if sc == nil {
		t.Fatalf("newNativeScrubber returned nil")
	}
	defer sc.Close()

	// Warm-up first frame (initializes VAAPI filter graph + mjpeg_vaapi encoder)
	tWarm := time.Now()
	jpg0, pts0, err := sc.ExtractFrame(0.0, true)
	if err != nil {
		t.Fatalf("warm-up fast frame failed: %v", err)
	}
	t.Logf("4K 10-bit warm-up frame (vaapi=%q): %v, size=%dB, pts=%.3fs", vaapiDev, time.Since(tWarm), len(jpg0), pts0)

	cfg, err := jpeg.DecodeConfig(bytes.NewReader(jpg0))
	if err != nil {
		t.Fatalf("failed to decode JPEG header: %v", err)
	}
	if cfg.Width != 1920 || cfg.Height != 1080 {
		t.Fatalf("expected crisp 1920x1080 preview JPEG, got %dx%d", cfg.Width, cfg.Height)
	}

	// Benchmark 5 fast keyframe seeks across the 4K file (forward + backward)
	fastTargets := []float64{1.2, 2.3, 3.4, 2.1, 0.8}
	tFast := time.Now()
	for _, ts := range fastTargets {
		jpg, pts, err := sc.ExtractFrame(ts, true)
		if err != nil || len(jpg) < 1000 {
			t.Fatalf("fast frame at %.2fs failed: err=%v len=%d", ts, err, len(jpg))
		}
		if pts < 0 || pts > 4.5 {
			t.Fatalf("unexpected pts=%.3f for target=%.2f", pts, ts)
		}
	}
	t.Logf("4K 10-bit fast keyframe avg: %v / frame", time.Since(tFast)/time.Duration(len(fastTargets)))

	// Benchmark sequential exact forward frames (reusing open decoder within same GOP!)
	exactTargets := []float64{1.10, 1.25, 1.40, 1.55, 1.70}
	tExact := time.Now()
	for _, ts := range exactTargets {
		jpg, pts, err := sc.ExtractFrame(ts, false)
		if err != nil || len(jpg) < 1000 {
			t.Fatalf("exact frame at %.2fs failed: err=%v len=%d", ts, err, len(jpg))
		}
		if pts < ts-0.1 || pts > ts+0.2 {
			t.Fatalf("expected exact pts near %.2f, got %.3f", ts, pts)
		}
	}
	t.Logf("4K 10-bit sequential exact avg: %v / frame", time.Since(tExact)/time.Duration(len(exactTargets)))
}
