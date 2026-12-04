/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package wav reads and writes the mono 16-bit PCM WAV files the media tests use.
package wav

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
)

var (
	// ErrUnsupported means the file is not mono 16-bit PCM WAV, is malformed,
	// or, from CheckPJMedia, is not laid out as pjmedia writes it.
	ErrUnsupported = errors.New("wav: unsupported format")
	// ErrLengthMismatch means the data chunk length differs from the bytes in the file.
	ErrLengthMismatch = errors.New("wav: data length does not match file size")
)

// Info describes a parsed file.
type Info struct {
	SampleRate    uint32
	Channels      uint16
	BitsPerSample uint16
	DataOffset    int64
	DataBytes     uint32
	// RIFFSize is the RIFF chunk's length field.
	RIFFSize   uint32
	Format     uint16
	ByteRate   uint32
	BlockAlign uint16
}

const headerSize = 44

// Read parses a mono 16-bit PCM file whose data chunk is the last chunk.
func Read(path string) (Info, []int16, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Info{}, nil, err
	}
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return Info{}, nil, fmt.Errorf("%w: not a RIFF/WAVE file", ErrUnsupported)
	}
	info := Info{RIFFSize: binary.LittleEndian.Uint32(b[4:])}
	haveFmt := false
	pos := int64(12)
	for {
		if pos+8 > int64(len(b)) {
			return Info{}, nil, fmt.Errorf("%w: no data chunk", ErrUnsupported)
		}
		id := string(b[pos : pos+4])
		size := binary.LittleEndian.Uint32(b[pos+4:])
		body := pos + 8
		switch id {
		case "fmt ":
			if size < 16 || body+16 > int64(len(b)) {
				return Info{}, nil, fmt.Errorf("%w: short fmt chunk", ErrUnsupported)
			}
			f := b[body:]
			if info.Format = binary.LittleEndian.Uint16(f); info.Format != 1 {
				return Info{}, nil, fmt.Errorf("%w: format tag %d", ErrUnsupported, info.Format)
			}
			info.Channels = binary.LittleEndian.Uint16(f[2:])
			info.SampleRate = binary.LittleEndian.Uint32(f[4:])
			info.ByteRate = binary.LittleEndian.Uint32(f[8:])
			info.BlockAlign = binary.LittleEndian.Uint16(f[12:])
			info.BitsPerSample = binary.LittleEndian.Uint16(f[14:])
			if info.Channels != 1 || info.BitsPerSample != 16 {
				return Info{}, nil, fmt.Errorf("%w: %d channels, %d bits", ErrUnsupported, info.Channels, info.BitsPerSample)
			}
			haveFmt = true
		case "data":
			if !haveFmt {
				return Info{}, nil, fmt.Errorf("%w: data before fmt", ErrUnsupported)
			}
			info.DataOffset = body
			info.DataBytes = size
			rest := int64(len(b)) - body
			if int64(size) != rest || size%2 != 0 {
				return info, nil, fmt.Errorf("%w: header says %d bytes, file has %d", ErrLengthMismatch, size, rest)
			}
			s := make([]int16, size/2)
			for i := range s {
				s[i] = int16(binary.LittleEndian.Uint16(b[body+int64(2*i):]))
			}
			return info, s, nil
		}
		pos = body + int64(size) + int64(size&1)
	}
}

// CheckPJMedia accepts only the 44-byte header pjmedia's wav_writer writes
// for 8 kHz mono 16-bit PCM. info must come from a Read that returned no
// error, so the file size is DataOffset plus DataBytes.
func CheckPJMedia(info Info) error {
	for _, c := range []struct {
		field     string
		got, want int64
	}{
		{"DataOffset", info.DataOffset, headerSize},
		{"RIFFSize", int64(info.RIFFSize), info.DataOffset + int64(info.DataBytes) - 8},
		{"Format", int64(info.Format), 1},
		{"Channels", int64(info.Channels), 1},
		{"BitsPerSample", int64(info.BitsPerSample), 16},
		{"SampleRate", int64(info.SampleRate), 8000},
		{"ByteRate", int64(info.ByteRate), 16000},
		{"BlockAlign", int64(info.BlockAlign), 2},
		{"DataBytes mod 2", int64(info.DataBytes % 2), 0},
	} {
		if c.got != c.want {
			return fmt.Errorf("%w: %s is %d, pjmedia writes %d", ErrUnsupported, c.field, c.got, c.want)
		}
	}
	return nil
}

// Write writes samples as a mono 16-bit PCM file with a 44-byte header.
func Write(path string, sampleRate uint32, samples []int16) error {
	n := uint32(len(samples)) * 2
	b := make([]byte, headerSize, headerSize+int(n))
	copy(b[0:], "RIFF")
	binary.LittleEndian.PutUint32(b[4:], 36+n)
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], sampleRate)
	binary.LittleEndian.PutUint32(b[28:], sampleRate*2)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], n)
	for _, s := range samples {
		b = binary.LittleEndian.AppendUint16(b, uint16(s))
	}
	return os.WriteFile(path, b, 0o644)
}
