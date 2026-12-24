// Package aac implements a native AAC-LC encoder and decoder in pure Go.
//
// This is the raw AAC-LC encoder/decoder extracted from go2rtc's pkg/aac
// (MIT, https://github.com/AlexxIT/go2rtc) without the RTP/core wrappers.
// The decoder is derived from public-domain JAAD (see LICENSE.jaad).
package aac

import "eneverre/internal/bits"

const (
	TypeAACLC = 2 // Low Complexity
	TypeESCAPE = 31

	// AUTime is the number of PCM samples per channel in one AAC-LC access unit.
	AUTime = 1024
)

var sampleRates = [16]uint32{
	96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350,
	0, 0, 0, // protection from request sampleRates[15]
}

// SupportsRate reports whether the native AAC-LC codec supports the sample rate.
func SupportsRate(rate uint32) bool {
	return indexUint32(sampleRates[:13], rate) >= 0
}

// EncodeConfig serializes an MPEG-4 AudioSpecificConfig for the supported
// AAC-LC sample rates and mono/stereo channel layouts.
func EncodeConfig(objType byte, sampleRate uint32, channels byte, shortFrame bool) []byte {
	wr := bits.NewWriter(nil)

	if objType < TypeESCAPE {
		wr.WriteBits8(objType, 5)
	} else {
		wr.WriteBits8(TypeESCAPE, 5)
		wr.WriteBits8(objType-32, 6)
	}

	i := indexUint32(sampleRates[:], sampleRate)
	if i >= 0 {
		wr.WriteBits8(byte(i), 4)
	} else {
		wr.WriteBits8(0xF, 4)
		wr.WriteBits(sampleRate, 24)
	}

	wr.WriteBits8(channels, 4)

	// GASpecificConfig: frameLengthFlag, dependsOnCoreCoder, extensionFlag.
	wr.WriteBool(shortFrame)
	wr.WriteBit(0)
	wr.WriteBit(0)
	if int(objType) == 23 {
		wr.WriteBit(0) // dependsOnCoreCoder delay
		wr.WriteBit(0) // extension_flag
	}
	return wr.Bytes()
}

func indexUint32(s []uint32, v uint32) int {
	for i := range s {
		if v == s[i] {
			return i
		}
	}
	return -1
}

func parseLCConfig(conf []byte) (int, int, error) {
	r := bits.NewReader(conf)
	if r.ReadBits8(5) != TypeAACLC {
		if r.EOF {
			return 0, 0, errLCData
		}
		return 0, 0, errLCUnsupported
	}
	rate := int(r.ReadBits8(4))
	if rate == 15 {
		hz := r.ReadBits(24)
		rate = -1
		for i := 0; i < 13; i++ {
			if sampleRates[i] == hz {
				rate = i
				break
			}
		}
	}
	channels := int(r.ReadBits8(4))
	if r.EOF {
		return 0, 0, errLCData
	}
	if rate < 0 || rate >= 13 || channels < 1 || channels > 2 {
		return 0, 0, errLCUnsupported
	}
	// GASpecificConfig: frameLengthFlag, dependsOnCoreCoder, extensionFlag.
	if r.ReadBits8(2) != 0 {
		return 0, 0, errLCUnsupported
	}
	if extensionFlag := r.ReadBit() != 0; extensionFlag {
		if extensionFlag3 := r.ReadBit() != 0; extensionFlag3 {
			return 0, 0, errLCUnsupported
		}
	}
	if r.EOF {
		return 0, 0, errLCData
	}
	// Explicit SBR/PS is rejected above; reject implicit signaling in ASC too.
	if lcRemaining(r) >= 16 && r.ReadBits(11) == 0x2b7 {
		if r.ReadBits8(5) != 5 || r.ReadBit() != 0 {
			return 0, 0, errLCUnsupported
		}
		if r.EOF {
			return 0, 0, errLCData
		}
	}
	return rate, channels, nil
}
