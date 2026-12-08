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

package inject

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestPacket(t *testing.T) {
	got := Packet(true, 0x1234, 0x56789abc, 0xdeadbeef, []byte{1, 2})
	want := []byte{0x80, 0x80, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xad, 0xbe, 0xef, 1, 2}
	if !bytes.Equal(got, want) {
		t.Errorf("Packet = % x, want % x", got, want)
	}
	if got := Packet(false, 1, 2, 3, nil); got[1] != 0 {
		t.Errorf("no marker: second byte %#x, want 0 (PCMU)", got[1])
	}
}

func TestStreamNoCatchUp(t *testing.T) {
	// The first sleep overshoots by 50 ms: the next send follows the late
	// one by 20 ms, not at once.
	var at []time.Time
	clock := time.Unix(1000, 0)
	sleeps := 0
	s := Sender{
		Now: func() time.Time { return clock },
		Sleep: func(d time.Duration) {
			if sleeps++; sleeps == 1 {
				d += 50 * time.Millisecond
			}
			clock = clock.Add(d)
		},
		Send: func([]byte) error {
			at = append(at, clock)
			return nil
		},
	}
	if err := s.Stream(context.Background(), make([][]byte, 4), func(int, time.Time) {}); err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{0, 70, 90, 110}
	for i, a := range at {
		if got := a.Sub(at[0]); got != want[i]*time.Millisecond {
			t.Errorf("send %d at +%v, want +%v", i, got, want[i]*time.Millisecond)
		}
	}
}
