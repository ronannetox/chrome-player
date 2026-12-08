package main

import (
	"bufio"
	"context"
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
}

func printUsage(w io.Writer) {
	bw := bufio.NewWriter(w)
	fmt.Fprintln(bw, "Uso: chrome-player [-h] [-s LEGENDA] [--no-resume] [arquivo] [legendas ...]")
	fmt.Fprintln(bw)
	fmt.Fprintln(bw, "Reprodutor de mídia minimalista baseado no Google Chrome com suporte a múltiplos áudios, legendas e transcodificação por GPU.")
	fmt.Fprintln(bw)
	fmt.Fprintln(bw, "Argumentos posicionais:")
	fmt.Fprintln(bw, "  arquivo        Caminho opcional do arquivo de vídeo ou áudio (se omitido, abre a tela inicial)")
	fmt.Fprintln(bw, "  legendas       Arquivos de legenda opcionais (.srt, .vtt, .ass, .ssa)")
	fmt.Fprintln(bw)
	fmt.Fprintln(bw, "Opções:")
	fmt.Fprintln(bw, "  -h, --help     Mostra esta ajuda e sai")
	fmt.Fprintln(bw, "  -s, --sub ARQ  Adicionar arquivo de legenda externo (pode ser usado várias vezes)")
	fmt.Fprintln(bw, "  --no-resume    Iniciar do começo (0:00), ignorando o ponto salvo anteriormente")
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

	if args.media != "" {
		fi, err := os.Stat(args.media)
		if err != nil || fi.IsDir() {
			fmt.Fprintf(os.Stderr, "Arquivo não encontrado: %s\n", args.media)
			os.Exit(1)
		}
		args.media, _ = filepath.Abs(args.media)
	}
	for i, s := range args.extraSubs {
		args.extraSubs[i], _ = filepath.Abs(s)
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
	resetChromeWindowPlacement(profileDir)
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
			app.OpenFile(args.media, args.extraSubs)
		}()
	} else {
		app.MarkInitDone()
	}

	chromeCmd := exec.Command(
		"google-chrome",
		fmt.Sprintf("--app=http://127.0.0.1:%d/", port),
		"--user-data-dir="+profileDir,
		fmt.Sprintf("--window-size=%d,%d", windowWidth, windowHeight),
		"--class=chrome-player",
		"--ozone-platform-hint=auto",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--disable-background-networking",
		"--disable-sync",
		"--disable-default-apps",
		"--disable-component-update",
		"--no-pings",
		"--disable-features=Translate,OptimizationHints,MediaRouter",
		"--autoplay-policy=no-user-gesture-required",
	)
	chromeCmd.Stdout = os.Stdout
	chromeCmd.Stderr = os.Stderr
	_ = chromeCmd.Run()
}
