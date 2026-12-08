package main

import (
	"fmt"
	"strings"
)

const (
	windowWidth   = 1280
	windowHeight  = 720
	maxSavedFiles = 500
)

var mimeOverrides = map[string]string{
	".mkv":  "video/webm",
	".mka":  "audio/webm",
	".webm": "video/webm",
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".mov":  "video/quicktime",
	".ogv":  "video/ogg",
	".wmv":  "video/x-ms-wmv",
	".asf":  "video/x-ms-asf",
	".avi":  "video/x-msvideo",
	".flv":  "video/x-flv",
	".f4v":  "video/x-flv",
	".mpg":  "video/mpeg",
	".mpeg": "video/mpeg",
	".vob":  "video/mpeg",
	".ts":   "video/mp2t",
	".m2ts": "video/mp2t",
	".rmvb": "application/vnd.rn-realmedia-vbr",
	".rm":   "application/vnd.rn-realmedia",
	".3gp":  "video/3gpp",
	".divx": "video/x-msvideo",
	".mp3":  "audio/mpeg",
	".m4a":  "audio/mp4",
	".aac":  "audio/aac",
	".ogg":  "audio/ogg",
	".oga":  "audio/ogg",
	".opus": "audio/ogg",
	".flac": "audio/flac",
	".wav":  "audio/wav",
	".wma":  "audio/x-ms-wma",
}

var videoExtensions = map[string]bool{
	".mkv": true, ".webm": true, ".mp4": true, ".m4v": true, ".mov": true, ".ogv": true,
	".wmv": true, ".asf": true, ".avi": true, ".flv": true, ".f4v": true, ".mpg": true, ".mpeg": true,
	".vob": true, ".ts": true, ".m2ts": true, ".rmvb": true, ".rm": true, ".3gp": true, ".divx": true,
}

var audioExtensions = map[string]bool{
	".mp3": true, ".m4a": true, ".aac": true, ".ogg": true, ".oga": true, ".opus": true,
	".flac": true, ".wav": true, ".wma": true, ".mka": true,
}

var subtitleExtensions = map[string]bool{
	".srt": true, ".vtt": true, ".ass": true, ".ssa": true, ".sub": true,
}

var chromeNativeContainers = map[string]bool{
	".mp4": true, ".m4v": true, ".mov": true, ".webm": true, ".mkv": true, ".ogv": true,
	".mp3": true, ".m4a": true, ".aac": true, ".ogg": true, ".oga": true, ".opus": true,
	".flac": true, ".wav": true, ".mka": true,
}

var chromeNativeVideoCodecs = map[string]bool{
	"h264": true, "vp8": true, "vp9": true, "av1": true, "theora": true, "hevc": true,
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

func isMediaExt(ext string) bool {
	ext = strings.ToLower(ext)
	return videoExtensions[ext] || audioExtensions[ext]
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
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	default:
		return fmt.Sprintf("%dch", ch)
	}
}
