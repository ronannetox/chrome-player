package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
