package main

import (
	"encoding/binary"
	"io"
	"math"
	"os"
)

const (
	maxMoovBytes   = 64 * 1024 * 1024 // 64 MiB safety limit
	maxKeyframes   = 25000
	minAvgGopSecs  = 0.4
)

type mp4SttsEntry struct {
	count uint32
	delta uint32
}

type mp4CttsEntry struct {
	count  uint32
	offset int32
}

type mp4TrackData struct {
	handler        string
	timescale      uint32
	elstEmptyTicks uint64
	elstMediaTime  int64
	hasElstMedia   bool
	stts           []mp4SttsEntry
	ctts           []mp4CttsEntry
	stss           []uint32
}

// extractMP4Keyframes reads only the MP4/MOV moov box and returns the presentation
// timestamps (in seconds, rounded to 3 decimal places) of sync samples (keyframes)
// for the given 0-based video track index.
func extractMP4Keyframes(path string, targetVideoIdx int) []float64 {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil
	}
	fileSize := fi.Size()

	moovData := readMP4Moov(f, fileSize)
	if len(moovData) == 0 {
		return nil
	}

	var mvhdTimescale uint32
	var videoTracks []mp4TrackData

	walkMP4Boxes(moovData, func(boxType string, payload []byte) {
		switch boxType {
		case "mvhd":
			mvhdTimescale = parseMP4HeaderTimescale(payload)
		case "trak":
			td := parseMP4Trak(payload)
			if td.handler == "vide" {
				videoTracks = append(videoTracks, td)
			}
		}
	})

	if targetVideoIdx < 0 || targetVideoIdx >= len(videoTracks) {
		return nil
	}
	td := videoTracks[targetVideoIdx]
	if td.timescale == 0 || len(td.stts) == 0 || len(td.stss) < 2 {
		return nil
	}
	if len(td.stss) > maxKeyframes {
		return nil
	}

	var emptyDelaySec float64
	if td.elstEmptyTicks > 0 && mvhdTimescale > 0 {
		emptyDelaySec = float64(td.elstEmptyTicks) / float64(mvhdTimescale)
	}

	keyframes := computeKeyframeTimestamps(td, emptyDelaySec)
	if len(keyframes) < 2 {
		return nil
	}

	// If keyframes are already super dense (e.g. all-intra), seeking is already instant.
	span := keyframes[len(keyframes)-1] - keyframes[0]
	if span > 0 && span/float64(len(keyframes)-1) < minAvgGopSecs {
		return nil
	}

	return keyframes
}

func readMP4Moov(f *os.File, fileSize int64) []byte {
	var offset int64
	var hdr [16]byte

	for offset+8 <= fileSize {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil
		}
		if _, err := io.ReadFull(f, hdr[:8]); err != nil {
			return nil
		}

		size32 := binary.BigEndian.Uint32(hdr[0:4])
		boxType := string(hdr[4:8])
		headerSize := int64(8)
		var boxSize int64

		switch size32 {
		case 0:
			boxSize = fileSize - offset
		case 1:
			if offset+16 > fileSize {
				return nil
			}
			if _, err := io.ReadFull(f, hdr[8:16]); err != nil {
				return nil
			}
			extSize := binary.BigEndian.Uint64(hdr[8:16])
			if extSize > math.MaxInt64 {
				return nil
			}
			boxSize = int64(extSize)
			headerSize = 16
		default:
			boxSize = int64(size32)
		}

		if boxSize < headerSize || offset+boxSize > fileSize {
			return nil
		}

		if boxType == "moov" {
			payloadSize := boxSize - headerSize
			if payloadSize <= 0 || payloadSize > maxMoovBytes {
				return nil
			}
			buf := make([]byte, payloadSize)
			if _, err := io.ReadFull(f, buf); err != nil {
				return nil
			}
			return buf
		}

		offset += boxSize
	}
	return nil
}

func walkMP4Boxes(data []byte, fn func(boxType string, payload []byte)) {
	n := len(data)
	off := 0
	for off+8 <= n {
		size32 := binary.BigEndian.Uint32(data[off : off+4])
		boxType := string(data[off+4 : off+8])
		hdrSize := 8
		var boxSize int

		switch size32 {
		case 0:
			boxSize = n - off
		case 1:
			if off+16 > n {
				return
			}
			extSize := binary.BigEndian.Uint64(data[off+8 : off+16])
			if extSize > uint64(n-off) {
				return
			}
			boxSize = int(extSize)
			hdrSize = 16
		default:
			boxSize = int(size32)
		}

		if boxSize < hdrSize || off+boxSize > n {
			return
		}
		fn(boxType, data[off+hdrSize:off+boxSize])
		off += boxSize
	}
}

func parseMP4HeaderTimescale(payload []byte) uint32 {
	if len(payload) < 16 {
		return 0
	}
	version := payload[0]
	if version == 0 {
		return binary.BigEndian.Uint32(payload[12:16])
	}
	if version == 1 && len(payload) >= 24 {
		return binary.BigEndian.Uint32(payload[20:24])
	}
	return 0
}

func parseMP4Trak(payload []byte) mp4TrackData {
	var td mp4TrackData
	walkMP4Boxes(payload, func(boxType string, body []byte) {
		switch boxType {
		case "edts":
			walkMP4Boxes(body, func(t string, b []byte) {
				if t == "elst" {
					parseMP4Elst(b, &td)
				}
			})
		case "mdia":
			walkMP4Boxes(body, func(t string, b []byte) {
				switch t {
				case "mdhd":
					td.timescale = parseMP4HeaderTimescale(b)
				case "hdlr":
					if len(b) >= 12 {
						td.handler = string(b[8:12])
					}
				case "minf":
					walkMP4Boxes(b, func(mt string, mb []byte) {
						if mt == "stbl" {
							parseMP4Stbl(mb, &td)
						}
					})
				}
			})
		}
	})
	return td
}

func parseMP4Elst(payload []byte, td *mp4TrackData) {
	if len(payload) < 8 {
		return
	}
	version := payload[0]
	entryCount := binary.BigEndian.Uint32(payload[4:8])
	off := 8

	for i := uint32(0); i < entryCount; i++ {
		var segDur uint64
		var mediaTime int64
		if version == 0 {
			if off+12 > len(payload) {
				return
			}
			segDur = uint64(binary.BigEndian.Uint32(payload[off : off+4]))
			mediaTime = int64(int32(binary.BigEndian.Uint32(payload[off+4 : off+8])))
			off += 12
		} else if version == 1 {
			if off+20 > len(payload) {
				return
			}
			segDur = binary.BigEndian.Uint64(payload[off : off+8])
			mediaTime = int64(binary.BigEndian.Uint64(payload[off+8 : off+16]))
			off += 20
		} else {
			return
		}

		if mediaTime == -1 {
			td.elstEmptyTicks += segDur
		} else {
			td.elstMediaTime = mediaTime
			td.hasElstMedia = true
			return
		}
	}
}

func parseMP4Stbl(payload []byte, td *mp4TrackData) {
	walkMP4Boxes(payload, func(boxType string, b []byte) {
		switch boxType {
		case "stts":
			if len(b) < 8 {
				return
			}
			count := binary.BigEndian.Uint32(b[4:8])
			maxEntries := uint32((len(b) - 8) / 8)
			if count > maxEntries {
				count = maxEntries
			}
			entries := make([]mp4SttsEntry, 0, count)
			for i := uint32(0); i < count; i++ {
				off := 8 + int(i)*8
				entries = append(entries, mp4SttsEntry{
					count: binary.BigEndian.Uint32(b[off : off+4]),
					delta: binary.BigEndian.Uint32(b[off+4 : off+8]),
				})
			}
			td.stts = entries

		case "ctts":
			if len(b) < 8 {
				return
			}
			count := binary.BigEndian.Uint32(b[4:8])
			maxEntries := uint32((len(b) - 8) / 8)
			if count > maxEntries {
				count = maxEntries
			}
			entries := make([]mp4CttsEntry, 0, count)
			for i := uint32(0); i < count; i++ {
				off := 8 + int(i)*8
				entries = append(entries, mp4CttsEntry{
					count:  binary.BigEndian.Uint32(b[off : off+4]),
					offset: int32(binary.BigEndian.Uint32(b[off+4 : off+8])),
				})
			}
			td.ctts = entries

		case "stss":
			if len(b) < 8 {
				return
			}
			count := binary.BigEndian.Uint32(b[4:8])
			maxEntries := uint32((len(b) - 8) / 4)
			if count > maxEntries {
				count = maxEntries
			}
			if count > maxKeyframes {
				return
			}
			syncs := make([]uint32, 0, count)
			for i := uint32(0); i < count; i++ {
				off := 8 + int(i)*4
				syncs = append(syncs, binary.BigEndian.Uint32(b[off:off+4]))
			}
			td.stss = syncs
		}
	})
}

func computeKeyframeTimestamps(td mp4TrackData, emptyDelaySec float64) []float64 {
	sttsIdx := 0
	var sttsUsed uint32
	var curDTS int64

	cttsIdx := 0
	var cttsUsed uint32

	curSample := uint32(1)
	out := make([]float64, 0, len(td.stss))
	tsScale := float64(td.timescale)

	for _, targetSample := range td.stss {
		if targetSample < curSample {
			continue
		}
		need := targetSample - curSample

		// Advance stts cursor by `need` samples in O(runs)
		rem := need
		for rem > 0 && sttsIdx < len(td.stts) {
			avail := td.stts[sttsIdx].count - sttsUsed
			if avail == 0 {
				sttsIdx++
				sttsUsed = 0
				continue
			}
			step := rem
			if avail < step {
				step = avail
			}
			curDTS += int64(step) * int64(td.stts[sttsIdx].delta)
			sttsUsed += step
			rem -= step
			if sttsUsed >= td.stts[sttsIdx].count {
				sttsIdx++
				sttsUsed = 0
			}
		}

		// Advance ctts cursor by `need` samples and read offset at targetSample
		var cttsOffset int64
		if len(td.ctts) > 0 {
			remC := need
			for remC > 0 && cttsIdx < len(td.ctts) {
				avail := td.ctts[cttsIdx].count - cttsUsed
				if avail == 0 {
					cttsIdx++
					cttsUsed = 0
					continue
				}
				step := remC
				if avail < step {
					step = avail
				}
				cttsUsed += step
				remC -= step
				if cttsUsed >= td.ctts[cttsIdx].count {
					cttsIdx++
					cttsUsed = 0
				}
			}
			for cttsIdx < len(td.ctts) && cttsUsed >= td.ctts[cttsIdx].count {
				cttsIdx++
				cttsUsed = 0
			}
			if cttsIdx < len(td.ctts) {
				cttsOffset = int64(td.ctts[cttsIdx].offset)
			}
		}

		curSample = targetSample

		ptsTicks := curDTS + cttsOffset
		if td.hasElstMedia {
			ptsTicks -= td.elstMediaTime
		}
		ptsSec := float64(ptsTicks)/tsScale + emptyDelaySec
		if ptsSec < 0 {
			ptsSec = 0
		}
		rounded := math.Round(ptsSec*1000) / 1000
		if len(out) == 0 || rounded > out[len(out)-1] {
			out = append(out, rounded)
		}
	}

	return out
}
