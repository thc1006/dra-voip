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

package wav_test

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/wav"
)

// header builds a 44-byte mono 16-bit header with the given data length field.
func header(channels uint16, rate, dataLen uint32) []byte {
	h := make([]byte, 44)
	copy(h[0:], "RIFF")
	binary.LittleEndian.PutUint32(h[4:], 36+dataLen)
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1)
	binary.LittleEndian.PutUint16(h[22:], channels)
	binary.LittleEndian.PutUint32(h[24:], rate)
	binary.LittleEndian.PutUint32(h[28:], rate*uint32(channels)*2)
	binary.LittleEndian.PutUint16(h[32:], channels*2)
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], dataLen)
	return h
}

func writeFile(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x.wav")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRoundTrip(t *testing.T) {
	want := make([]int16, 1600)
	for i := range want {
		want[i] = int16(i*37 - 20000)
	}
	p := filepath.Join(t.TempDir(), "rt.wav")
	if err := wav.Write(p, 8000, want); err != nil {
		t.Fatal(err)
	}
	info, got, err := wav.Read(p)
	if err != nil {
		t.Fatal(err)
	}
	wantInfo := wav.Info{
		SampleRate: 8000, Channels: 1, BitsPerSample: 16, DataOffset: 44, DataBytes: 3200,
		RIFFSize: 36 + 3200, BlockAlign: 2, Format: 1, ByteRate: 16000,
	}
	if info != wantInfo {
		t.Errorf("info %+v, want %+v", info, wantInfo)
	}
	if err := wav.CheckPJMedia(info); err != nil {
		t.Errorf("CheckPJMedia: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Error("samples differ after round trip")
	}
}

func TestReadKilledWriter(t *testing.T) {
	b := append(header(1, 8000, 0), make([]byte, 3200)...)
	info, s, err := wav.Read(writeFile(t, b))
	if !errors.Is(err, wav.ErrLengthMismatch) {
		t.Fatalf("got %v, want ErrLengthMismatch", err)
	}
	// The header is still reported, so a caller can say which length is wrong.
	if info.DataOffset != 44 || info.DataBytes != 0 || info.RIFFSize != 36 || info.SampleRate != 8000 || info.BlockAlign != 2 || s != nil {
		t.Errorf("info %+v, %d samples", info, len(s))
	}
}

func TestReadTrailingBytes(t *testing.T) {
	b := append(header(1, 8000, 3200), make([]byte, 3200+2)...)
	_, _, err := wav.Read(writeFile(t, b))
	if !errors.Is(err, wav.ErrLengthMismatch) {
		t.Fatalf("got %v, want ErrLengthMismatch", err)
	}
}

func TestReadEmpty(t *testing.T) {
	info, s, err := wav.Read(writeFile(t, header(1, 8000, 0)))
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 0 || info.DataBytes != 0 {
		t.Errorf("got %d samples, info %+v", len(s), info)
	}
}

func TestReadStereo(t *testing.T) {
	b := append(header(2, 8000, 3200), make([]byte, 3200)...)
	_, _, err := wav.Read(writeFile(t, b))
	if !errors.Is(err, wav.ErrUnsupported) {
		t.Fatalf("got %v, want ErrUnsupported", err)
	}
}

func TestReadSkipsExtraChunk(t *testing.T) {
	h := header(1, 8000, 4)
	list := append([]byte("LIST\x03\x00\x00\x00abc"), 0) // odd size, one pad byte
	b := append(slices.Clone(h[:36]), list...)
	b = append(b, h[36:]...)
	b = append(b, 1, 0, 0xff, 0x7f)
	info, s, err := wav.Read(writeFile(t, b))
	if err != nil {
		t.Fatal(err)
	}
	if info.DataOffset != 56 || !slices.Equal(s, []int16{1, 32767}) {
		t.Errorf("info %+v samples %v", info, s)
	}
}

func TestReadGarbage(t *testing.T) {
	_, _, err := wav.Read(writeFile(t, []byte("not a wav file at all, really")))
	if !errors.Is(err, wav.ErrUnsupported) {
		t.Fatalf("got %v, want ErrUnsupported", err)
	}
}

func TestCheckPJMedia(t *testing.T) {
	// edit changes one header field of a valid 100-sample file.
	file := func(edit func(h []byte)) string {
		h := header(1, 8000, 200)
		edit(h)
		return writeFile(t, append(h, make([]byte, 200)...))
	}
	good, _, err := wav.Read(file(func([]byte) {}))
	if err != nil {
		t.Fatal(err)
	}
	if err := wav.CheckPJMedia(good); err != nil {
		t.Fatalf("valid header: %v", err)
	}
	extra := header(1, 8000, 2)
	extra = append(append(slices.Clone(extra[:36]), "LIST\x02\x00\x00\x00ab"...), extra[36:]...)
	binary.LittleEndian.PutUint32(extra[4:], uint32(len(extra)+2-8))
	for _, tc := range []struct {
		field string
		path  string
		info  func(i *wav.Info)
	}{
		// Files Read accepts but pjmedia never writes.
		{field: "DataOffset", path: writeFile(t, append(extra, 0, 0))},
		{field: "RIFFSize", path: file(func(h []byte) { binary.LittleEndian.PutUint32(h[4:], 0) })},
		{field: "SampleRate", path: file(func(h []byte) { binary.LittleEndian.PutUint32(h[24:], 16000) })},
		{field: "ByteRate", path: file(func(h []byte) { binary.LittleEndian.PutUint32(h[28:], 8000) })},
		{field: "BlockAlign", path: file(func(h []byte) { binary.LittleEndian.PutUint16(h[32:], 4) })},
		// Values Read already refuses, checked here on their own.
		{field: "Format", info: func(i *wav.Info) { i.Format = 3 }},
		{field: "Channels", info: func(i *wav.Info) { i.Channels = 2 }},
		{field: "BitsPerSample", info: func(i *wav.Info) { i.BitsPerSample = 8 }},
		{field: "DataBytes", info: func(i *wav.Info) { i.DataBytes--; i.RIFFSize-- }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			info := good
			if tc.path != "" {
				if info, _, err = wav.Read(tc.path); err != nil {
					t.Fatalf("Read: %v", err)
				}
			} else {
				tc.info(&info)
			}
			err := wav.CheckPJMedia(info)
			if !errors.Is(err, wav.ErrUnsupported) || !strings.Contains(err.Error(), tc.field) {
				t.Errorf("got %v, want ErrUnsupported naming %s", err, tc.field)
			}
		})
	}
}

func TestReadOddDataLength(t *testing.T) {
	b := append(header(1, 8000, 3), 1, 2, 3)
	_, _, err := wav.Read(writeFile(t, b))
	if !errors.Is(err, wav.ErrLengthMismatch) {
		t.Fatalf("got %v, want ErrLengthMismatch", err)
	}
}

func TestReadNonPCM(t *testing.T) {
	h := header(1, 8000, 2)
	binary.LittleEndian.PutUint16(h[20:], 3) // IEEE float
	_, _, err := wav.Read(writeFile(t, append(h, 0, 0)))
	if !errors.Is(err, wav.ErrUnsupported) || !strings.Contains(err.Error(), "format tag 3") {
		t.Fatalf("got %v, want ErrUnsupported naming the format tag", err)
	}
}

func TestReadShortFmt(t *testing.T) {
	cut := header(1, 8000, 0)[:30] // fmt body ends before the bits field
	small := header(1, 8000, 0)
	binary.LittleEndian.PutUint32(small[16:], 14)
	for name, b := range map[string][]byte{"file ends inside fmt": cut, "fmt size under 16": small} {
		t.Run(name, func(t *testing.T) {
			_, _, err := wav.Read(writeFile(t, b))
			if !errors.Is(err, wav.ErrUnsupported) || !strings.Contains(err.Error(), "short fmt chunk") {
				t.Fatalf("got %v, want ErrUnsupported short fmt chunk", err)
			}
		})
	}
}

// The file is sparse; Read refuses it by its size, without reading it.
func TestReadTooLarge(t *testing.T) {
	p := writeFile(t, header(1, 8000, 0))
	if err := os.Truncate(p, wav.MaxFileBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := wav.Read(p); !errors.Is(err, wav.ErrTooLarge) {
		t.Fatalf("got %v, want ErrTooLarge", err)
	}
}

// A data length past the end of the file is a mismatch, before any samples
// are made.
func TestReadDataPastEnd(t *testing.T) {
	_, s, err := wav.Read(writeFile(t, append(header(1, 8000, 0xfffffffe), 0, 0)))
	if !errors.Is(err, wav.ErrLengthMismatch) || s != nil {
		t.Fatalf("got %d samples, %v; want ErrLengthMismatch", len(s), err)
	}
}

func TestWriteOverflow(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.wav")
	if err := wav.Write(p, 1<<31, nil); err == nil {
		t.Fatal("byte rate over 32 bits: want error")
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file written anyway: %v", err)
	}
}
