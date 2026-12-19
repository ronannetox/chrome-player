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
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type cliArgs struct {
	media     string
	extraSubs []string
	noResume  bool
	showHelp  bool
	daemon    bool
	noDaemon  bool
	wait      bool
}

func printUsage(w io.Writer) {
	bw := bufio.NewWriter(w)
	fmt.Fprintln(bw, "Uso: chrome-player [-h] [-s LEGENDA] [--no-resume] [--daemon|--no-daemon] [--wait] [arquivo|pasta] [legendas ...]")
	fmt.Fprintln(bw)
	fmt.Fprintln(bw, "Reprodutor minimalista baseado no Google Chrome com suporte a vídeos, áudios, imagens, GIFs e apresentação de slides.")
	fmt.Fprintln(bw)
	fmt.Fprintln(bw, "Argumentos posicionais:")
	fmt.Fprintln(bw, "  arquivo|pasta  Arquivo de vídeo, áudio, imagem, GIF ou pasta de imagens para slides (se omitido, abre a tela inicial)")
	fmt.Fprintln(bw, "  legendas       Arquivos de legenda opcionais (.srt, .vtt, .ass, .ssa)")
	fmt.Fprintln(bw)
	fmt.Fprintln(bw, "Opções:")
	fmt.Fprintln(bw, "  -h, --help     Mostra esta ajuda e sai")
	fmt.Fprintln(bw, "  -s, --sub ARQ  Adicionar arquivo de legenda externo (pode ser usado várias vezes)")
	fmt.Fprintln(bw, "  --no-resume    Iniciar do começo (0:00), ignorando o ponto salvo anteriormente")
	fmt.Fprintln(bw, "  --daemon       Executar em segundo plano (usado pelo serviço systemd --user)")
	fmt.Fprintln(bw, "  --no-daemon    Ignorar o daemon e abrir uma instância isolada")
	fmt.Fprintln(bw, "  --wait         Aguardar a janela fechar antes de sair (ao usar o daemon)")
	_ = bw.Flush()
}

func parseArgs(argv []string) (cliArgs, error) {
	var res cliArgs
	var positional []string

	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			positional = append(positional, argv[i+1:]...)
			break
		}
		switch {
		case arg == "-h" || arg == "--help":
			res.showHelp = true
			return res, nil
		case arg == "--no-resume":
			res.noResume = true
		case arg == "--daemon":
			res.daemon = true
		case arg == "--no-daemon":
			res.noDaemon = true
		case arg == "--wait":
			res.wait = true
		case arg == "-s" || arg == "--sub":
			if i+1 >= len(argv) {
				return res, fmt.Errorf("opção %s requer um caminho de arquivo", arg)
			}
			i++
			res.extraSubs = append(res.extraSubs, argv[i])
		case strings.HasPrefix(arg, "--sub="):
			res.extraSubs = append(res.extraSubs, strings.TrimPrefix(arg, "--sub="))
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			return res, fmt.Errorf("opção desconhecida: %s", arg)
		default:
			positional = append(positional, arg)
		}
	}

	if len(positional) > 0 {
		res.media = positional[0]
		res.extraSubs = append(res.extraSubs, positional[1:]...)
	}
	return res, nil
}

func isDebugEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("CHROME_PLAYER_DEBUG")))
	return v == "1" || v == "true"
}

func commonChromeArgs(debug bool) []string {
	args := []string{
		"--class=chrome-player",
		"--ozone-platform=x11",
		"--no-first-run",
		"--no-default-browser-check",
		"--password-store=basic",
		"--disable-background-networking",
		"--disable-sync",
		"--disable-default-apps",
		"--disable-component-update",
		"--disable-domain-reliability",
		"--disable-client-side-phishing-detection",
		"--no-pings",
		"--disable-features=Translate,OptimizationHints,MediaRouter,BackForwardCache,AutofillServerCommunication,CertificateTransparencyComponentUpdater,Vulkan,VulkanFromANGLE,DefaultANGLEVulkan",
		"--enable-features=AcceleratedVideoDecodeLinuxGL,AcceleratedVideoDecodeLinuxZeroCopyGL",
		"--autoplay-policy=no-user-gesture-required",
	}
	if !debug {
		args = append(args, "--log-level=3")
	}
	return args
}

func buildChromeDaemonArgs(profileDir string, debug bool) []string {
	// Omit --disable-extensions here: in recent Chrome, combining it with
	// --no-startup-window causes the browser process to exit immediately with
	// status 0 even when --keep-alive-for-test is passed.
	args := []string{
		"--user-data-dir=" + profileDir,
		"--no-startup-window",
		"--keep-alive-for-test",
	}
	return append(args, commonChromeArgs(debug)...)
}

func buildChromeArgs(port int, profileDir string, bounds WindowBounds, debug bool) []string {
	args := []string{
		fmt.Sprintf("--app=http://127.0.0.1:%d/", port),
		"--user-data-dir=" + profileDir,
		"--disable-extensions",
	}
	args = append(args, chromeWindowArgs(bounds)...)
	return append(args, commonChromeArgs(debug)...)
}

func main() {
	args, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		printUsage(os.Stderr)
		os.Exit(2)
	}
	if args.showHelp {
		printUsage(os.Stdout)
		return
	}
	if args.daemon {
		if args.noDaemon {
			fmt.Fprintln(os.Stderr, "As opções --daemon e --no-daemon não podem ser usadas juntas.")
			os.Exit(2)
		}
		if args.media != "" || len(args.extraSubs) > 0 {
			fmt.Fprintln(os.Stderr, "A opção --daemon não aceita arquivos, pastas ou legendas.")
			os.Exit(2)
		}
		if err := runDaemon(isDebugEnabled()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	isDir := false
	if args.media != "" {
		fi, err := os.Stat(args.media)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Arquivo ou pasta não encontrado: %s\n", args.media)
			os.Exit(1)
		}
		args.media, _ = filepath.Abs(args.media)
		isDir = fi.IsDir()
		if isDir && !hasAnyImageInDir(args.media) {
			fmt.Fprintf(os.Stderr, "Nenhuma imagem encontrada na pasta: %s\n", args.media)
			os.Exit(1)
		}
	}
	for i, s := range args.extraSubs {
		args.extraSubs[i], _ = filepath.Abs(s)
	}

	if !args.noDaemon {
		req := daemonOpenRequest{
			Media:              args.media,
			IsDir:              isDir,
			ExtraSubs:          args.extraSubs,
			NoResume:           args.noResume,
			XdgActivationToken: os.Getenv("XDG_ACTIVATION_TOKEN"),
			DesktopStartupID:   os.Getenv("DESKTOP_STARTUP_ID"),
		}
		if handled, err := tryOpenViaDaemon(getDaemonSocketPath(), req, args.wait); handled {
			if err == nil {
				return
			}
			fmt.Fprintf(os.Stderr, "Aviso: falha ao abrir via daemon (%v); iniciando instância isolada.\n", err)
		}
	}

	configDir := getConfigDir()
	stateStore := NewStateStore(configDir)

	baseTmp, err := os.MkdirTemp("", "chrome-player-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Erro ao criar diretório temporário: %v\n", err)
		os.Exit(1)
	}
	defer os.RemoveAll(baseTmp)

	fallbackProfile := filepath.Join(baseTmp, "profile")
	workRoot := filepath.Join(baseTmp, "work")
	_ = os.MkdirAll(fallbackProfile, 0o755)
	_ = os.MkdirAll(workRoot, 0o755)

	profileDir, profileLock := acquireChromeProfile(configDir, fallbackProfile)
	prepareChromeWindowPrefs(profileDir)
	if profileLock != nil {
		defer func() {
			_ = syscall.Flock(int(profileLock.Fd()), syscall.LOCK_UN)
			_ = profileLock.Close()
		}()
	}

	app := NewAppContext(workRoot, stateStore, !args.noResume)
	defer app.Cleanup()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Erro ao iniciar servidor local: %v\n", err)
		os.Exit(1)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	srv := &http.Server{Handler: makeHandler(app)}
	go func() {
		_ = srv.Serve(ln)
	}()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_ = srv.Shutdown(ctx)
		cancel()
	}()

	if args.media != "" {
		go func() {
			defer app.MarkInitDone()
			if isDir {
				_, _ = app.OpenFolder(args.media)
			} else {
				app.OpenFile(args.media, args.extraSubs)
			}
		}()
	} else {
		app.MarkInitDone()
	}

	debug := isDebugEnabled()
	winBounds := resolveWindowBounds(DefaultWindowConfig)
	chromeCmd := exec.Command("google-chrome", buildChromeArgs(port, profileDir, winBounds, debug)...)
	if debug {
		chromeCmd.Stdout = os.Stdout
		chromeCmd.Stderr = os.Stderr
	}
	if err := chromeCmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			fmt.Fprintf(os.Stderr, "Erro ao iniciar o Google Chrome: %v\n", err)
			os.Exit(1)
		}
	}
}
