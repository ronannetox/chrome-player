# chrome-player

Reprodutor de mídia minimalista em Go baseado no Google Chrome, com suporte a:

- **Múltiplas faixas de áudio (dual audio)** e codecs não nativos (AC-3, E-AC-3, DTS) via `ffmpeg`
- **Legendas** embutidas (SRT, ASS, SSA, WebVTT) e externas (detecção automática, drag-and-drop, UTF-8/CP1252) com liga/desliga rápido
- **Transcodificação por GPU Intel VAAPI** (`h264_vaapi -low_power 1`) para `.wmv`, `.mpg`, `.avi`, `.flv`, `.ts`, etc., e remux instantâneo para H.264
- **Tela inicial** com seletor nativo de arquivos (`zenity` / `kdialog`) quando aberto sem argumentos
- **Perfil isolado e retomada de reprodução** no estilo VLC (`~/.config/chrome-player/`)

## Compilar e instalar

```bash
make test
make install
```

## Atalhos

- `Espaço` / `K` — reproduzir/pausar
- `←` / `→` ou `J` / `L` — voltar/avançar 5s (`Shift` = 30s)
- `↑` / `↓` — volume
- `M` — mudo
- `F` / duplo clique — tela cheia
- `[` / `]` — velocidade
- `A` — trocar faixa de áudio
- `C` / `V` — ligar/desligar legenda
- `S` — alternar legenda
- `0` / `Home` — voltar para 0:00
- `Ctrl+O` — abrir outro arquivo
- `Q` — fechar
