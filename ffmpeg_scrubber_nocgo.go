//go:build !cgo

package main

import "errors"

type nativeScrubber struct{}

func newNativeScrubber(mediaPath string, videoIdx int, vaapiDevice string, maxWidth int) *nativeScrubber {
	return nil
}

func (s *nativeScrubber) ExtractFrame(targetSec float64, fastMode bool) ([]byte, float64, error) {
	return nil, targetSec, errors.New("cgo disabled")
}

func (s *nativeScrubber) Close() {}
