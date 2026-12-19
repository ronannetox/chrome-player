# chrome-player

Reprodutor de mídia minimalista em Go baseado no Google Chrome, com suporte a:

- **Múltiplas faixas de áudio (dual audio)** e codecs não nativos (AC-3, E-AC-3, DTS) via `ffmpeg`
- **Legendas** embutidas (SRT, ASS, SSA, WebVTT) e externas (detecção automática, drag-and-drop, UTF-8/CP1252) com liga/desliga rápido
- **Transcodificação por GPU Intel VAAPI** (`h264_vaapi -low_power 1`) para `.wmv`, `.mpg`, `.avi`, `.flv`, `.ts`, etc., e remux instantâneo para H.264
- **Imagens, GIFs e apresentação de slides automática**: visualizador de imagens e GIFs (sem opção de retomada), zoom/rotação e modo slide automático para todas as imagens de uma pasta (`chrome-player /caminho/da/pasta` ou botão "Abrir pasta (Slides)")
- **Tela inicial** com seletor nativo de arquivos e pastas (`zenity` / `kdialog`) quando aberto sem argumentos
- **Perfil isolado e retomada de reprodução** no estilo VLC (`~/.config/chrome-player/`) para vídeos e áudios

## Compilar e instalar

```bash
make test
make install
```

## Inicialização instantânea (serviço `systemd --user`)

Assim como o `emacs --daemon` + `emacsclient`, o `chrome-player` pode rodar em segundo plano mantendo o processo do Google Chrome aquecido (sem janela visível). Sempre que o serviço estiver ativo, qualquer chamada a `chrome-player` (terminal ou gerenciador de arquivos) conecta ao daemon via socket em `$XDG_RUNTIME_DIR/chrome-player.sock` e abre uma nova janela imediatamente; se o daemon não estiver rodando, o player abre no modo isolado normalmente.

```bash
systemctl --user daemon-reload
systemctl --user enable --now chrome-player.service
```

Comandos úteis:
- `systemctl --user status chrome-player.service` — verificar status
- `chrome-player --no-daemon arquivo.mp4` — ignorar o daemon e abrir uma instância isolada
- `chrome-player --wait arquivo.mp4` — aguardar a janela fechar antes de retornar no terminal

## Atalhos

### Geral
- `O` / `Ctrl+O` — abrir outro arquivo (vídeo, áudio, imagem ou GIF)
- `Ctrl+Shift+O` — abrir pasta de imagens como apresentação de slides
- `F` / duplo clique — tela cheia
- `Q` — fechar

### Vídeo e Áudio
- `Espaço` / `K` — reproduzir/pausar
- `←` / `→` ou `J` / `L` — voltar/avançar 5s (`Shift` = 30s)
- `↑` / `↓` — volume
- `M` — mudo
- `[` / `]` — velocidade
- `A` — trocar faixa de áudio
- `C` / `V` — ligar/desligar legenda
- `S` — alternar legenda
- `0` / `Home` — voltar para 0:00

### Imagens, GIFs e Slides
- `Espaço` / `K` — iniciar/pausar apresentação automática de slides
- `←` / `→` ou `J` / `L` — imagem anterior / próxima imagem
- `Home` / `End` — primeira / última imagem da pasta
- `+` / `-` ou roda do mouse — zoom (`0` redefine para 100%)
- `R` — girar 90° (`Shift+R` anti-horário)
- `[` / `]` — diminuir/aumentar intervalo entre slides
