package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestParseArgsDaemonFlags(t *testing.T) {
	args, err := parseArgs([]string{"--daemon"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !args.daemon || args.noDaemon || args.wait {
		t.Fatalf("unexpected parsed flags: %+v", args)
	}

	args, err = parseArgs([]string{"--no-daemon", "--wait", "--no-resume", "video.mp4", "-s", "sub.srt"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if args.daemon || !args.noDaemon || !args.wait || !args.noResume || args.media != "video.mp4" || len(args.extraSubs) != 1 || args.extraSubs[0] != "sub.srt" {
		t.Fatalf("unexpected parsed flags: %+v", args)
	}
}

func TestBuildChromeDaemonArgs(t *testing.T) {
	args := buildChromeDaemonArgs("/tmp/profile", false)
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--user-data-dir=/tmp/profile",
		"--no-startup-window",
		"--keep-alive-for-test",
		"--password-store=basic",
		"--log-level=3",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in daemon args: %s", want, joined)
		}
	}
	for _, forbid := range []string{"--app=", "--window-size=", "--window-position=", "--start-maximized", "--disable-extensions"} {
		if strings.Contains(joined, forbid) {
			t.Fatalf("did not expect %q in daemon args: %s", forbid, joined)
		}
	}
}

func TestMergeActivationEnv(t *testing.T) {
	base := []string{"PATH=/usr/bin", "XDG_ACTIVATION_TOKEN=old", "DESKTOP_STARTUP_ID=old-id", "HOME=/tmp"}
	got := mergeActivationEnv(base, "new-tok", "")
	m := map[string]string{}
	for _, kv := range got {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	if m["XDG_ACTIVATION_TOKEN"] != "new-tok" {
		t.Fatalf("expected updated XDG_ACTIVATION_TOKEN, got %q", m["XDG_ACTIVATION_TOKEN"])
	}
	if _, exists := m["DESKTOP_STARTUP_ID"]; exists {
		t.Fatalf("expected stale DESKTOP_STARTUP_ID to be removed")
	}
	if m["PATH"] != "/usr/bin" || m["HOME"] != "/tmp" {
		t.Fatalf("unexpected env preservation: %v", m)
	}
}

func TestSDNotify(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "notify.sock")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sockPath, Net: "unixgram"})
	if err != nil {
		t.Fatalf("listen unixgram: %v", err)
	}
	defer conn.Close()

	t.Setenv("NOTIFY_SOCKET", sockPath)
	sdNotify("READY=1")

	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 64)
	n, _, err := conn.ReadFromUnix(buf)
	if err != nil {
		t.Fatalf("read notify: %v", err)
	}
	if string(buf[:n]) != "READY=1" {
		t.Fatalf("got %q, want READY=1", string(buf[:n]))
	}
}

func TestWaitForChromeSingleton(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "SingletonSocket")

	// Stale symlink should be ignored.
	if err := os.Symlink("/tmp/nonexistent-old-socket", sock); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	startedAt := time.Now().Add(2 * time.Second)
	exited := make(chan struct{})
	stop := make(chan struct{})
	var chromeErr error

	if err := waitForChromeSingleton(dir, startedAt, 80*time.Millisecond, exited, &chromeErr, stop); err == nil {
		t.Fatalf("expected timeout when only stale socket exists")
	}

	// Early chrome exit should return immediately without hanging.
	_ = os.Remove(sock)
	chromeErr = errors.New("boom")
	close(exited)
	if err := waitForChromeSingleton(dir, time.Now(), time.Second, exited, &chromeErr, stop); err == nil {
		t.Fatalf("expected error on early chrome exit")
	}

	// Fresh symlink should succeed.
	_ = os.Remove(sock)
	exited2 := make(chan struct{})
	var chromeErr2 error
	now := time.Now()
	go func() {
		time.Sleep(40 * time.Millisecond)
		_ = os.Symlink("/tmp/nonexistent-new-socket", sock)
	}()
	if err := waitForChromeSingleton(dir, now, time.Second, exited2, &chromeErr2, stop); err != nil {
		t.Fatalf("expected fresh socket to succeed, got: %v", err)
	}
}

func TestAcquirePersistentChromeProfile(t *testing.T) {
	cfgDir := t.TempDir()
	p1, f1, err := acquirePersistentChromeProfile(cfgDir)
	if err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}
	if filepath.Base(p1) != "chrome-profile" {
		t.Fatalf("unexpected profile dir: %s", p1)
	}
	if _, _, err := acquirePersistentChromeProfile(cfgDir); err == nil {
		t.Fatalf("expected second acquire to fail while locked")
	}
	_ = syscall.Flock(int(f1.Fd()), syscall.LOCK_UN)
	_ = f1.Close()

	_, f2, err := acquirePersistentChromeProfile(cfgDir)
	if err != nil {
		t.Fatalf("re-acquire after unlock failed: %v", err)
	}
	_ = syscall.Flock(int(f2.Fd()), syscall.LOCK_UN)
	_ = f2.Close()
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", desc)
}

func openSSE(t *testing.T, port int) (context.CancelFunc, *http.Response) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/events", port), nil)
	if err != nil {
		cancel()
		t.Fatalf("new sse req: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("do sse req: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		_ = resp.Body.Close()
		t.Fatalf("sse status = %d, want 200", resp.StatusCode)
	}
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, ":") {
		cancel()
		_ = resp.Body.Close()
		t.Fatalf("unexpected sse banner: %q err=%v", line, err)
	}
	return cancel, resp
}

func TestDaemonServerLifecycleAndClient(t *testing.T) {
	tmp := t.TempDir()
	sockPath := filepath.Join(tmp, "chrome-player.sock")

	// Missing socket should report not alive and not handled.
	if isDaemonAlive(sockPath) {
		t.Fatalf("expected missing daemon socket not alive")
	}
	if handled, err := tryOpenViaDaemon(sockPath, daemonOpenRequest{}, false); handled || err != nil {
		t.Fatalf("expected handled=false, err=nil for missing socket; got %v, %v", handled, err)
	}

	ds := newDaemonServer(filepath.Join(tmp, "work"), filepath.Join(tmp, "profile"), NewStateStore(tmp), false)
	ds.startupGrace = 180 * time.Millisecond
	ds.disconnectGrace = 120 * time.Millisecond

	var mu sync.Mutex
	var lastPort int
	var lastReq daemonOpenRequest
	var failOpen error

	ds.openWindowFn = func(port int, req daemonOpenRequest, connected <-chan struct{}) error {
		mu.Lock()
		defer mu.Unlock()
		lastPort = port
		lastReq = req
		return failOpen
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: ds.handler()}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		_ = srv.Close()
		ds.closeAllSessions()
	}()

	if !isDaemonAlive(sockPath) {
		t.Fatalf("expected daemon socket alive")
	}

	// 1. Open empty window with activation token.
	handled, err := tryOpenViaDaemon(sockPath, daemonOpenRequest{
		XdgActivationToken: "tok-123",
		DesktopStartupID:   "id-456",
	}, false)
	if !handled || err != nil {
		t.Fatalf("tryOpenViaDaemon failed: handled=%v err=%v", handled, err)
	}
	mu.Lock()
	port1, req1 := lastPort, lastReq
	mu.Unlock()
	if req1.XdgActivationToken != "tok-123" || req1.DesktopStartupID != "id-456" {
		t.Fatalf("unexpected open params: req=%+v", req1)
	}

	// Verify HTML includes daemonMode:true.
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port1))
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), `"daemonMode":true`) || !strings.Contains(string(body), `"window":{"width":1024,"height":768,"center":true}`) {
		t.Fatalf("expected daemonMode and centered 1024x768 window config in rendered page")
	}

	// Connect SSE and verify session survives past startupGrace.
	cancelSSE1, sseResp1 := openSSE(t, port1)
	time.Sleep(220 * time.Millisecond)
	if ds.sessionCount() != 1 {
		t.Fatalf("expected 1 active session while SSE connected, got %d", ds.sessionCount())
	}

	// Simulate page reload: disconnect and reconnect within disconnectGrace.
	cancelSSE1()
	_ = sseResp1.Body.Close()
	time.Sleep(40 * time.Millisecond)
	cancelSSE2, sseResp2 := openSSE(t, port1)
	time.Sleep(150 * time.Millisecond)
	if ds.sessionCount() != 1 {
		t.Fatalf("expected session to survive reload, got %d", ds.sessionCount())
	}

	// Close window (drop SSE) and verify cleanup after disconnectGrace.
	cancelSSE2()
	_ = sseResp2.Body.Close()
	waitUntil(t, time.Second, "session cleanup after disconnect", func() bool {
		return ds.sessionCount() == 0
	})

	// 2. Open with --wait, verify --wait unblocks when session closes.
	waitDone := make(chan error, 1)
	go func() {
		_, err := tryOpenViaDaemon(sockPath, daemonOpenRequest{}, true)
		waitDone <- err
	}()
	waitUntil(t, time.Second, "second session created", func() bool {
		return ds.sessionCount() == 1
	})
	mu.Lock()
	port2 := lastPort
	mu.Unlock()
	cancelSSE3, sseResp3 := openSSE(t, port2)
	select {
	case err := <-waitDone:
		t.Fatalf("wait returned early: %v", err)
	case <-time.After(60 * time.Millisecond):
	}
	cancelSSE3()
	_ = sseResp3.Body.Close()
	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("wait returned error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for --wait client to exit")
	}

	// 3. Session that never connects expires after startupGrace.
	handled, err = tryOpenViaDaemon(sockPath, daemonOpenRequest{}, false)
	if !handled || err != nil {
		t.Fatalf("open never-connecting session failed: %v %v", handled, err)
	}
	waitUntil(t, time.Second, "never-connected session expiration", func() bool {
		return ds.sessionCount() == 0
	})

	// 4. Failed openWindowFn cleans up immediately and reports handled=true with error.
	mu.Lock()
	failOpen = errors.New("chrome failed")
	mu.Unlock()
	handled, err = tryOpenViaDaemon(sockPath, daemonOpenRequest{}, false)
	if !handled || err == nil {
		t.Fatalf("expected handled=true and error on open failure; got %v, %v", handled, err)
	}
	if ds.sessionCount() != 0 {
		t.Fatalf("expected 0 sessions after failed open, got %d", ds.sessionCount())
	}
}

func TestRunPickerCommandCancelsPromptly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	start := time.Now()
	go func() {
		time.Sleep(60 * time.Millisecond)
		cancel()
	}()
	_, err := runPickerCommand(ctx, "sh", "-c", "sleep 30")
	if err == nil {
		t.Fatalf("expected error on canceled command")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("command took too long to terminate on cancel: %v", elapsed)
	}
}

func TestCancelDialogEndpoint(t *testing.T) {
	tmp := t.TempDir()
	app := NewAppContext(tmp, NewStateStore(tmp), true)
	dctx, finish := app.beginDialog(context.Background())
	defer finish()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http.Server{Handler: makeHandler(app)}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	resp, err := http.Post(fmt.Sprintf("http://%s/dialog/cancel", ln.Addr().String()), "", nil)
	if err != nil {
		t.Fatalf("POST /dialog/cancel: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}
	select {
	case <-dctx.Done():
	case <-time.After(time.Second):
		t.Fatalf("expected dialog context to be canceled")
	}
}
