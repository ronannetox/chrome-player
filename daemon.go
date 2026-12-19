package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultStartupGrace    = 30 * time.Second
	defaultDisconnectGrace = 1500 * time.Millisecond
)

type daemonOpenRequest struct {
	Media              string   `json:"media,omitempty"`
	IsDir              bool     `json:"isDir,omitempty"`
	ExtraSubs          []string `json:"extraSubs,omitempty"`
	NoResume           bool     `json:"noResume,omitempty"`
	XdgActivationToken string   `json:"xdgActivationToken,omitempty"`
	DesktopStartupID   string   `json:"desktopStartupId,omitempty"`
}

type daemonOpenResponse struct {
	OK        bool   `json:"ok"`
	SessionID string `json:"sessionId,omitempty"`
	Error     string `json:"error,omitempty"`
}

func getDaemonSocketPath() string {
	if dir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); dir != "" {
		return filepath.Join(dir, "chrome-player.sock")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("chrome-player-%d.sock", os.Getuid()))
}

func sdNotify(state string) {
	sock := os.Getenv("NOTIFY_SOCKET")
	if sock == "" {
		return
	}
	if strings.HasPrefix(sock, "@") {
		sock = "\x00" + sock[1:]
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		return
	}
	defer conn.Close()
	_, _ = conn.Write([]byte(state))
}

func mergeActivationEnv(base []string, xdgToken, desktopStartupID string) []string {
	out := make([]string, 0, len(base)+2)
	for _, kv := range base {
		if strings.HasPrefix(kv, "XDG_ACTIVATION_TOKEN=") || strings.HasPrefix(kv, "DESKTOP_STARTUP_ID=") {
			continue
		}
		out = append(out, kv)
	}
	if xdgToken != "" {
		out = append(out, "XDG_ACTIVATION_TOKEN="+xdgToken)
	}
	if desktopStartupID != "" {
		out = append(out, "DESKTOP_STARTUP_ID="+desktopStartupID)
	}
	return out
}

func newUnixHTTPClient(sockPath string, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sockPath)
			},
			DisableKeepAlives: true,
		},
	}
}

func isDaemonAlive(sockPath string) bool {
	client := newUnixHTTPClient(sockPath, time.Second)
	resp, err := client.Get("http://unix/health")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func tryOpenViaDaemon(sockPath string, req daemonOpenRequest, wait bool) (bool, error) {
	if _, err := os.Lstat(sockPath); err != nil {
		return false, nil
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return false, err
	}

	client := newUnixHTTPClient(sockPath, 15*time.Second)
	resp, err := client.Post("http://unix/open", "application/json", bytes.NewReader(payload))
	if err != nil {
		return false, nil
	}
	defer resp.Body.Close()

	var openResp daemonOpenResponse
	if err := json.NewDecoder(resp.Body).Decode(&openResp); err != nil {
		return true, fmt.Errorf("resposta inválida do daemon: %w", err)
	}
	if resp.StatusCode != http.StatusOK || !openResp.OK {
		if openResp.Error != "" {
			return true, errors.New(openResp.Error)
		}
		return true, fmt.Errorf("daemon retornou status %d", resp.StatusCode)
	}

	if wait && openResp.SessionID != "" {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		waitClient := newUnixHTTPClient(sockPath, 0)
		waitURL := "http://unix/wait?id=" + url.QueryEscape(openResp.SessionID)
		waitReq, err := http.NewRequestWithContext(ctx, http.MethodGet, waitURL, nil)
		if err == nil {
			if waitResp, err := waitClient.Do(waitReq); err == nil {
				_ = waitResp.Body.Close()
			}
		}
	}
	return true, nil
}

type daemonSession struct {
	id              string
	workRoot        string
	app             *AppContext
	ln              net.Listener
	srv             *http.Server
	port            int
	disconnectGrace time.Duration
	onClose         func(id string)

	mu            sync.Mutex
	clients       int
	everConnected bool
	closed        bool
	timer         *time.Timer
	connectedCh   chan struct{}
	doneCh        chan struct{}
}

func (s *daemonSession) ClientConnected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.clients++
	if !s.everConnected {
		s.everConnected = true
		close(s.connectedCh)
	}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	return true
}

func (s *daemonSession) ClientDisconnected() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if s.clients > 0 {
		s.clients--
	}
	noClients := s.clients == 0
	if noClients && s.timer == nil {
		s.timer = time.AfterFunc(s.disconnectGrace, s.close)
	}
	s.mu.Unlock()

	if noClients && s.app != nil {
		s.app.CancelDialog()
	}
}

func (s *daemonSession) Done() <-chan struct{} {
	return s.doneCh
}

func (s *daemonSession) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	close(s.doneCh)
	s.mu.Unlock()

	if s.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_ = s.srv.Shutdown(ctx)
		cancel()
	}
	if s.ln != nil {
		_ = s.ln.Close()
	}
	if s.app != nil {
		s.app.Cleanup()
	}
	if s.workRoot != "" {
		_ = os.RemoveAll(s.workRoot)
	}
	if s.onClose != nil {
		s.onClose(s.id)
	}
}

type daemonServer struct {
	baseTmp         string
	profileDir      string
	stateStore      *StateStore
	windowCfg       WindowConfig
	debug           bool
	startupGrace    time.Duration
	disconnectGrace time.Duration
	openWindowFn    func(port int, req daemonOpenRequest, connected <-chan struct{}) error

	mu           sync.Mutex
	seq          int
	shuttingDown bool
	sessions     map[string]*daemonSession
}

func newDaemonServer(baseTmp, profileDir string, stateStore *StateStore, debug bool) *daemonServer {
	d := &daemonServer{
		baseTmp:         baseTmp,
		profileDir:      profileDir,
		stateStore:      stateStore,
		windowCfg:       DefaultWindowConfig,
		debug:           debug,
		startupGrace:    defaultStartupGrace,
		disconnectGrace: defaultDisconnectGrace,
		sessions:        make(map[string]*daemonSession),
	}
	d.openWindowFn = d.launchChromeWindow
	return d
}

func (d *daemonServer) launchChromeWindow(port int, req daemonOpenRequest, connected <-chan struct{}) error {
	bounds := resolveWindowBounds(d.windowCfg)
	args := buildChromeArgs(port, d.profileDir, bounds, d.debug)
	cmd := exec.Command("google-chrome", args...)
	cmd.Env = mergeActivationEnv(os.Environ(), req.XdgActivationToken, req.DesktopStartupID)
	if d.debug {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("erro ao abrir janela do Google Chrome: %w", err)
	}
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-waitCh:
		if err != nil {
			return fmt.Errorf("Google Chrome falhou ao abrir a janela: %w", err)
		}
		return nil
	case <-connected:
		return nil
	case <-timer.C:
		return fmt.Errorf("tempo esgotado ao abrir janela do Google Chrome")
	}
}

func (d *daemonServer) removeSession(id string) {
	d.mu.Lock()
	delete(d.sessions, id)
	d.mu.Unlock()
}

func (d *daemonServer) getSession(id string) *daemonSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sessions[id]
}

func (d *daemonServer) sessionCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.sessions)
}

func (d *daemonServer) openSession(req daemonOpenRequest) (*daemonSession, error) {
	d.mu.Lock()
	if d.shuttingDown {
		d.mu.Unlock()
		return nil, errors.New("daemon está sendo encerrado")
	}
	d.seq++
	id := fmt.Sprintf("w%d", d.seq)
	d.mu.Unlock()

	workRoot := filepath.Join(d.baseTmp, "win_"+id)
	if err := os.MkdirAll(workRoot, 0o755); err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = os.RemoveAll(workRoot)
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port

	app := NewAppContext(workRoot, d.stateStore, !req.NoResume)
	sess := &daemonSession{
		id:              id,
		workRoot:        workRoot,
		app:             app,
		ln:              ln,
		port:            port,
		disconnectGrace: d.disconnectGrace,
		onClose:         d.removeSession,
		connectedCh:     make(chan struct{}),
		doneCh:          make(chan struct{}),
	}
	sess.srv = &http.Server{Handler: makeHandlerWithLifecycle(app, sess)}

	d.mu.Lock()
	if d.shuttingDown {
		d.mu.Unlock()
		_ = ln.Close()
		_ = os.RemoveAll(workRoot)
		return nil, errors.New("daemon está sendo encerrado")
	}
	d.sessions[id] = sess
	d.mu.Unlock()

	sess.mu.Lock()
	sess.timer = time.AfterFunc(d.startupGrace, sess.close)
	sess.mu.Unlock()

	go func() {
		_ = sess.srv.Serve(ln)
	}()

	if req.Media != "" {
		go func() {
			defer app.MarkInitDone()
			if req.IsDir {
				_, _ = app.OpenFolder(req.Media)
			} else {
				app.OpenFile(req.Media, req.ExtraSubs)
			}
		}()
	} else {
		app.MarkInitDone()
	}

	if err := d.openWindowFn(port, req, sess.connectedCh); err != nil {
		sess.close()
		return nil, err
	}
	return sess, nil
}

func (d *daemonServer) closeAllSessions() {
	d.mu.Lock()
	d.shuttingDown = true
	list := make([]*daemonSession, 0, len(d.sessions))
	for _, s := range d.sessions {
		list = append(list, s)
	}
	d.mu.Unlock()

	for _, s := range list {
		s.close()
	}
}

func (d *daemonServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("/open", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req daemonOpenRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(daemonOpenResponse{OK: false, Error: "requisição inválida"})
			return
		}
		sess, err := d.openSession(req)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(daemonOpenResponse{OK: false, Error: err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(daemonOpenResponse{OK: true, SessionID: sess.id})
	})
	mux.HandleFunc("/wait", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		sess := d.getSession(id)
		if sess == nil {
			w.WriteHeader(http.StatusOK)
			return
		}
		select {
		case <-sess.Done():
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func waitForChromeSingleton(profileDir string, startedAt time.Time, timeout time.Duration, chromeExited <-chan struct{}, chromeErr *error, stop <-chan struct{}) error {
	socketPath := filepath.Join(profileDir, "SingletonSocket")
	minMod := startedAt.Truncate(time.Second)
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-chromeExited:
			if *chromeErr != nil {
				return fmt.Errorf("Google Chrome encerrou durante a inicialização: %w", *chromeErr)
			}
			return errors.New("Google Chrome encerrou inesperadamente durante a inicialização")
		case <-stop:
			return errors.New("inicialização cancelada")
		default:
		}
		if fi, err := os.Lstat(socketPath); err == nil && !fi.ModTime().Before(minMod) {
			return nil
		}
		select {
		case <-chromeExited:
			if *chromeErr != nil {
				return fmt.Errorf("Google Chrome encerrou durante a inicialização: %w", *chromeErr)
			}
			return errors.New("Google Chrome encerrou inesperadamente durante a inicialização")
		case <-stop:
			return errors.New("inicialização cancelada")
		case <-deadline.C:
			return errors.New("tempo esgotado aguardando o Google Chrome iniciar")
		case <-ticker.C:
		}
	}
}

func stopChromeProcess(cmd *exec.Cmd, chromeExited <-chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	select {
	case <-chromeExited:
		return
	default:
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-chromeExited:
	case <-timer.C:
		_ = cmd.Process.Kill()
		<-chromeExited
	}
}

func runDaemon(debug bool) error {
	sockPath := getDaemonSocketPath()
	if isDaemonAlive(sockPath) {
		return fmt.Errorf("daemon já está em execução em %s", sockPath)
	}
	_ = os.MkdirAll(filepath.Dir(sockPath), 0o700)
	_ = os.Remove(sockPath)

	configDir := getConfigDir()
	profileDir, profileLock, err := acquirePersistentChromeProfile(configDir)
	if err != nil {
		return fmt.Errorf("não foi possível travar o perfil do Chrome em %s (outro chrome-player está em execução?): %w", configDir, err)
	}
	defer func() {
		_ = syscall.Flock(int(profileLock.Fd()), syscall.LOCK_UN)
		_ = profileLock.Close()
	}()
	prepareChromeWindowPrefs(profileDir)

	baseTmp, err := os.MkdirTemp("", "chrome-player-daemon-*")
	if err != nil {
		return fmt.Errorf("erro ao criar diretório temporário do daemon: %w", err)
	}
	defer os.RemoveAll(baseTmp)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	go func() {
		<-sigCh
		stopOnce.Do(func() { close(stopCh) })
	}()

	startedAt := time.Now()
	chromeCmd := exec.Command("google-chrome", buildChromeDaemonArgs(profileDir, debug)...)
	if debug {
		chromeCmd.Stdout = os.Stdout
		chromeCmd.Stderr = os.Stderr
	}
	if err := chromeCmd.Start(); err != nil {
		return fmt.Errorf("erro ao iniciar o Google Chrome em segundo plano: %w", err)
	}
	chromeExited := make(chan struct{})
	var chromeErr error
	go func() {
		chromeErr = chromeCmd.Wait()
		close(chromeExited)
	}()

	if err := waitForChromeSingleton(profileDir, startedAt, 15*time.Second, chromeExited, &chromeErr, stopCh); err != nil {
		select {
		case <-stopCh:
			stopChromeProcess(chromeCmd, chromeExited)
			return nil
		default:
		}
		stopChromeProcess(chromeCmd, chromeExited)
		return err
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		stopChromeProcess(chromeCmd, chromeExited)
		return fmt.Errorf("erro ao abrir socket do daemon em %s: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o600)
	defer os.Remove(sockPath)

	stateStore := NewStateStore(configDir)
	ds := newDaemonServer(baseTmp, profileDir, stateStore, debug)
	srv := &http.Server{Handler: ds.handler()}
	go func() {
		_ = srv.Serve(ln)
	}()

	shutdownServer := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
		_ = ln.Close()
		ds.closeAllSessions()
	}

	sdNotify("READY=1")

	select {
	case <-stopCh:
		sdNotify("STOPPING=1")
		shutdownServer()
		stopChromeProcess(chromeCmd, chromeExited)
		return nil
	case <-chromeExited:
		shutdownServer()
		if chromeErr != nil {
			return fmt.Errorf("Google Chrome em segundo plano encerrou: %w", chromeErr)
		}
		return errors.New("Google Chrome em segundo plano encerrou inesperadamente")
	}
}
