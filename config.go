package main

import (
	"fmt"
	"os/exec"
	"strings"
	"sync"
)

type cachedBinResult struct {
	path string
	err  error
}

var binPathCache sync.Map

func lookPathCached(name string) (string, error) {
	if v, ok := binPathCache.Load(name); ok {
		res := v.(cachedBinResult)
		return res.path, res.err
	}
	p, err := exec.LookPath(name)
	binPathCache.Store(name, cachedBinResult{path: p, err: err})
	return p, err
}

const (
	maxSavedFiles = 500
)

var mimeOverrides = map[string]string{
	// Video
	".mkv":    "video/webm",
	".webm":   "video/webm",
	".mp4":    "video/mp4",
	".m4v":    "video/mp4",
	".mov":    "video/quicktime",
	".ogv":    "video/ogg",
	".ogm":    "video/x-ogm+ogg",
	".wmv":    "video/x-ms-wmv",
	".asf":    "video/x-ms-asf",
	".wtv":    "video/x-ms-asf",
	".dvr-ms": "video/x-ms-asf",
	".avi":    "video/x-msvideo",
	".divx":   "video/x-msvideo",
	".flv":    "video/x-flv",
	".f4v":    "video/x-flv",
	".swf":    "application/x-shockwave-flash",
	".mpg":    "video/mpeg",
	".mpeg":   "video/mpeg",
	".m2v":    "video/mpeg",
	".m1v":    "video/mpeg",
	".mpv":    "video/mpeg",
	".vob":    "video/mpeg",
	".ts":     "video/mp2t",
	".m2ts":   "video/mp2t",
	".mts":    "video/mp2t",
	".rmvb":   "application/vnd.rn-realmedia-vbr",
	".rm":     "application/vnd.rn-realmedia",
	".3gp":    "video/3gpp",
	".3g2":    "video/3gpp2",
	".mxf":    "application/mxf",
	".dv":     "video/dv",
	".fli":    "video/x-flic",
	".flc":    "video/x-flic",
	".y4m":    "video/x-raw-yuv",
	// Audio
	".mp3":   "audio/mpeg",
	".mp2":   "audio/mpeg",
	".mp1":   "audio/mpeg",
	".m4a":   "audio/mp4",
	".m4b":   "audio/mp4",
	".m4r":   "audio/mp4",
	".alac":  "audio/mp4",
	".aac":   "audio/aac",
	".ogg":   "audio/ogg",
	".oga":   "audio/ogg",
	".opus":  "audio/ogg",
	".spx":   "audio/ogg",
	".flac":  "audio/flac",
	".wav":   "audio/wav",
	".wma":   "audio/x-ms-wma",
	".mka":   "audio/webm",
	".aiff":  "audio/aiff",
	".aif":   "audio/aiff",
	".aifc":  "audio/aiff",
	".ac3":   "audio/ac3",
	".eac3":  "audio/eac3",
	".dts":   "audio/vnd.dts",
	".dtshd": "audio/vnd.dts.hd",
	".ape":   "audio/x-ape",
	".wv":    "audio/x-wavpack",
	".mpc":   "audio/x-musepack",
	".amr":   "audio/AMR",
	".awb":   "audio/amr-wb",
	".caf":   "audio/x-caf",
	".tta":   "audio/x-tta",
	".dsf":   "audio/x-dsf",
	".dff":   "audio/x-dff",
	".au":    "audio/basic",
	".snd":   "audio/basic",
	".ra":    "audio/x-realaudio",
	".shn":   "audio/x-shorten",
	// Image
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".jpe":  "image/jpeg",
	".jfif": "image/jpeg",
	".png":  "image/png",
	".apng": "image/apng",
	".gif":  "image/gif",
	".webp": "image/webp",
	".bmp":  "image/bmp",
	".svg":  "image/svg+xml",
	".ico":  "image/x-icon",
	".avif": "image/avif",
}

var videoExtensions = map[string]bool{
	".mkv": true, ".webm": true, ".mp4": true, ".m4v": true, ".mov": true, ".ogv": true, ".ogm": true,
	".wmv": true, ".asf": true, ".wtv": true, ".dvr-ms": true, ".avi": true, ".divx": true,
	".flv": true, ".f4v": true, ".swf": true, ".mpg": true, ".mpeg": true, ".m2v": true, ".m1v": true, ".mpv": true,
	".vob": true, ".ts": true, ".m2ts": true, ".mts": true, ".rmvb": true, ".rm": true,
	".3gp": true, ".3g2": true, ".mxf": true, ".dv": true, ".fli": true, ".flc": true, ".y4m": true,
}

var audioExtensions = map[string]bool{
	".mp3": true, ".mp2": true, ".mp1": true, ".m4a": true, ".m4b": true, ".m4r": true, ".alac": true,
	".aac": true, ".ogg": true, ".oga": true, ".opus": true, ".spx": true, ".flac": true, ".wav": true,
	".wma": true, ".mka": true, ".aiff": true, ".aif": true, ".aifc": true, ".ac3": true, ".eac3": true,
	".dts": true, ".dtshd": true, ".ape": true, ".wv": true, ".mpc": true, ".amr": true, ".awb": true,
	".caf": true, ".tta": true, ".dsf": true, ".dff": true, ".au": true, ".snd": true, ".ra": true, ".shn": true,
}

var subtitleExtensions = map[string]bool{
	".srt": true, ".vtt": true, ".ass": true, ".ssa": true, ".sub": true,
}

var imageExtensions = map[string]bool{
	".jpg": true, ".jpeg": true, ".jpe": true, ".jfif": true,
	".png": true, ".apng": true, ".gif": true, ".webp": true,
	".bmp": true, ".svg": true, ".ico": true, ".avif": true,
}

var chromeNativeContainers = map[string]bool{
	".mp4": true, ".m4v": true, ".mov": true, ".webm": true, ".mkv": true,
	".mp3": true, ".m4a": true, ".m4b": true, ".m4r": true, ".aac": true,
	".ogg": true, ".oga": true, ".opus": true, ".flac": true, ".wav": true, ".mka": true,
}

var chromeNativeVideoCodecs = map[string]bool{
	"h264": true, "vp8": true, "vp9": true, "av1": true, "hevc": true,
}

var vaapiHwdecCodecs = map[string]bool{
	"h264": true, "hevc": true, "vp8": true, "vp9": true,
	"av1": true, "vc1": true, "wmv3": true, "mpeg2video": true,
}

var chromeNativeAudioCodecs = map[string]bool{
	"aac": true, "opus": true, "vorbis": true, "mp3": true, "flac": true,
	"pcm_s16le": true, "pcm_s24le": true, "pcm_f32le": true, "pcm_u8": true,
}

var bitmapSubCodecs = map[string]bool{
	"hdmv_pgs_subtitle": true, "dvd_subtitle": true, "dvb_subtitle": true,
	"xsub": true, "pgssub": true, "vobsub": true,
}

var langNames = map[string]string{
	"por": "Português", "pt": "Português",
	"pt-br": "Português (BR)", "pt_br": "Português (BR)", "pob": "Português (BR)", "pb": "Português (BR)",
	"pt-pt": "Português (PT)", "pt_pt": "Português (PT)",
	"eng": "Inglês", "en": "Inglês", "en-us": "Inglês (US)", "en-gb": "Inglês (UK)",
	"spa": "Espanhol", "es": "Espanhol",
	"jpn": "Japonês", "ja": "Japonês", "jp": "Japonês",
	"fre": "Francês", "fra": "Francês", "fr": "Francês",
	"ger": "Alemão", "deu": "Alemão", "de": "Alemão",
	"ita": "Italiano", "it": "Italiano",
	"kor": "Coreano", "ko": "Coreano",
	"chi": "Chinês", "zho": "Chinês", "zh": "Chinês",
	"rus": "Russo", "ru": "Russo",
	"ara": "Árabe", "ar": "Árabe",
	"hin": "Hindi", "hi": "Hindi",
	"dut": "Holandês", "nld": "Holandês", "nl": "Holandês",
	"pol": "Polonês", "pl": "Polonês",
	"tur": "Turco", "tr": "Turco",
}

var portugueseCodes = map[string]bool{
	"por": true, "pt": true, "pt-br": true, "pt_br": true, "pob": true, "pb": true, "pt-pt": true, "pt_pt": true,
}

func isImageExt(ext string) bool {
	return imageExtensions[strings.ToLower(ext)]
}

func isMediaExt(ext string) bool {
	ext = strings.ToLower(ext)
	return videoExtensions[ext] || audioExtensions[ext] || imageExtensions[ext]
}

func isStandard8Bit420(pixFmt string) bool {
	return pixFmt == "" || pixFmt == "yuv420p" || pixFmt == "nv12" || pixFmt == "yuvj420p"
}

func isNativeAudioContainerCodec(ext, codec string) bool {
	if !chromeNativeContainers[ext] || !chromeNativeAudioCodecs[codec] {
		return false
	}
	switch ext {
	case ".ogg", ".oga", ".opus":
		return codec == "vorbis" || codec == "opus"
	case ".flac":
		return codec == "flac"
	case ".mp3":
		return codec == "mp3"
	case ".aac":
		return codec == "aac"
	case ".wav":
		return strings.HasPrefix(codec, "pcm_")
	case ".m4a", ".m4b", ".m4r", ".mp4", ".m4v", ".mov":
		return codec == "aac" || codec == "mp3" || codec == "flac" || codec == "opus"
	case ".webm", ".mka", ".mkv":
		return codec == "opus" || codec == "vorbis" || codec == "aac" || codec == "mp3" || codec == "flac"
	default:
		return true
	}
}

func langDisplay(code string) string {
	norm := strings.ToLower(strings.TrimSpace(code))
	if norm == "" || norm == "und" || norm == "unknown" {
		return ""
	}
	if name, ok := langNames[norm]; ok {
		return name
	}
	return strings.ToUpper(strings.TrimSpace(code))
}

func formatChannels(ch int) string {
	switch ch {
	case 0:
		return ""
	case 1:
		return "1.0"
	case 2:
		return "2.0"
	case 3:
		return "2.1"
	case 4:
		return "4.0"
	case 5:
		return "5.0"
	case 6:
		return "5.1"
	case 7:
		return "6.1"
	case 8:
		return "7.1"
	default:
		return fmt.Sprintf("%dch", ch)
	}
}
