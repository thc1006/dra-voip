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

package main

import (
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/experimental/voice"
	"github.com/thc1006/dra-voip/experimental/voice/substrate"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/wav"
)

func TestParseAddrPort(t *testing.T) {
	for in, ok := range map[string]bool{"127.0.0.1:5060": true, "10.42.0.1:5060": true, "127.0.0.1:0": false, "8.8.8.8:5060": false,
		"0.0.0.0:5060": false, "[::1]:5060": false, "localhost:5060": false, "224.0.0.1:5060": false} {
		if _, err := parseAddrPort(in); (err == nil) != ok {
			t.Errorf("parseAddrPort(%q) = %v, want ok %v", in, err, ok)
		}
	}
}

func TestParseRelays(t *testing.T) {
	for in, n := range map[string]int{"127.0.0.1": 1, "10.42.0.11,10.42.1.11": 2, "": 0, "10.42.0.11,": 0, "10.42.0.11, 10.42.1.11": 0, "10.42.0.11,8.8.8.8": 0} {
		if got, err := parseRelays(in); len(got) != n || (err == nil) != (n > 0) {
			t.Errorf("parseRelays(%q) = %v, %v, want %d", in, got, err, n)
		}
	}
}

func TestPrompt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prompt.wav")
	for _, tc := range []struct {
		name    string
		rate    uint32
		samples int
		frames  int // 0 if refused
	}{
		{"two frames", 8000, 2 * inject.Samples, 2},
		{"longest", 8000, maxFrames * inject.Samples, maxFrames},
		{"too long", 8000, (maxFrames + 1) * inject.Samples, 0},
		{"part of a frame", 8000, 2*inject.Samples + 1, 0},
		{"no samples", 8000, 0, 0},
		{"other rate", 16000, 2 * inject.Samples, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := wav.Write(path, tc.rate, make([]int16, tc.samples)); err != nil {
				t.Fatal(err)
			}
			if got, err := prompt(path); len(got) != tc.frames || (err == nil) != (tc.frames > 0) {
				t.Errorf("prompt() = %d frames, %v, want %d", len(got), err, tc.frames)
			}
		})
	}
}

func TestBackend(t *testing.T) {
	full := substrate.Client{Atespace: "a", Namespace: "n", Pool: "p", Runtime: "gvisor"}
	if got, err := backend("", "", "", substrate.Client{}); err != nil || got != (voice.Trusted{}) {
		t.Errorf("no flags = %+v, %v, want the worker in this process", got, err)
	}
	got, err := backend("", "x", "u", full)
	if b, ok := got.(voice.ActorBackend); err != nil || !ok || b.Name != "x" || b.UID != "u" {
		t.Errorf("Actor flags = %+v, %v, want Actor x", got, err)
	}
	for name, err := range map[string]error{
		"no UID":      second(backend("", "x", "", full)),
		"no Actor":    second(backend("", "", "", full)),
		"also worker": second(backend("http://127.0.0.1:1", "x", "u", full)),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func second(_ voice.Backend, err error) error { return err }
