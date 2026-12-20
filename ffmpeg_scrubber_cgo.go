//go:build cgo

package main

/*
#cgo pkg-config: libavformat libavcodec libavfilter libswscale libavutil
#include <stdlib.h>
#include "ffmpeg_scrubber.h"
*/
import "C"

import (
	"errors"
	"sync"
	"unsafe"
)

type nativeScrubber struct {
	mu     sync.Mutex
	ptr    *C.FFmpegScrubber
	closed bool
}

func newNativeScrubber(mediaPath string, videoIdx int, vaapiDevice string, maxWidth int) *nativeScrubber {
	cPath := C.CString(mediaPath)
	defer C.free(unsafe.Pointer(cPath))

	var cDev *C.char
	if vaapiDevice != "" {
		cDev = C.CString(vaapiDevice)
		defer C.free(unsafe.Pointer(cDev))
	}

	ptr := C.scrubber_open(cPath, C.int(videoIdx), cDev, C.int(maxWidth))
	if ptr == nil {
		return nil
	}
	return &nativeScrubber{ptr: ptr}
}

func (s *nativeScrubber) ExtractFrame(targetSec float64, fastMode bool) ([]byte, float64, error) {
	if s == nil {
		return nil, targetSec, errors.New("scrubber unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ptr == nil {
		return nil, targetSec, errors.New("scrubber closed")
	}

	fastInt := C.int(0)
	if fastMode {
		fastInt = 1
	}

	var outData *C.uint8_t
	var outSize C.size_t
	var outPTS C.double

	rc := C.scrubber_extract_frame(s.ptr, C.double(targetSec), fastInt, &outData, &outSize, &outPTS)
	if rc != 0 || outData == nil || outSize == 0 || outSize > 32*1024*1024 {
		if outData != nil {
			C.scrubber_free_buf(outData)
		}
		return nil, targetSec, errors.New("frame extraction failed")
	}
	defer C.scrubber_free_buf(outData)

	jpeg := C.GoBytes(unsafe.Pointer(outData), C.int(outSize))
	return jpeg, float64(outPTS), nil
}

func (s *nativeScrubber) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if s.ptr != nil {
		C.scrubber_close(s.ptr)
		s.ptr = nil
	}
}
