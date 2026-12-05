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

package wav

import (
	"encoding/binary"
	"errors"
	"path/filepath"
	"testing"
)

// 36 plus the data length is the RIFF size, so 2147483629 samples is the
// most; 2^31 used to wrap the data length to 0.
func TestHeaderLimits(t *testing.T) {
	for _, c := range []struct {
		rate    uint32
		samples int
		ok      bool
	}{
		{8000, 2147483629, true},
		{8000, 2147483630, false},
		{8000, 1 << 31, false},
		{1<<31 - 1, 0, true},
		{1 << 31, 0, false},
	} {
		h, err := pcmHeader(c.rate, c.samples)
		if (err == nil) != c.ok {
			t.Errorf("%d samples at %d Hz: %v, want ok %v", c.samples, c.rate, err, c.ok)
			continue
		}
		if c.ok && (binary.LittleEndian.Uint32(h[4:]) != 36+2*uint32(c.samples) || binary.LittleEndian.Uint32(h[28:]) != 2*c.rate) {
			t.Errorf("%d samples at %d Hz: header % x", c.samples, c.rate, h)
		}
	}
}

func TestReadLimit(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.wav")
	if err := Write(p, 8000, []int16{1, 2}); err != nil {
		t.Fatal(err)
	}
	if _, s, err := read(p, 48); err != nil || len(s) != 2 {
		t.Errorf("at the limit: %d samples, %v", len(s), err)
	}
	if _, _, err := read(p, 47); !errors.Is(err, ErrTooLarge) {
		t.Errorf("over the limit: %v, want ErrTooLarge", err)
	}
}
