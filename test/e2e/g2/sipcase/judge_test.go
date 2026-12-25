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
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// tcpdumpStderr is what tcpdump prints for the bridge capture of writeRun.
const tcpdumpStderr = "tcpdump: listening on br0, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n" +
	"4089 packets captured\n4089 packets received by filter\n0 packets dropped by kernel\n"

const approved = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"

// writeRun lays out G0b's recorded m01 call in a new directory as the
// kind driver leaves a run, with the M13 fixture logs and a journal of
// relay-1 only, and returns the directory.
func writeRun(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	read := func(path ...string) []byte {
		b, err := os.ReadFile(filepath.Join(path...))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	top, _ := json.Marshal(topology.G0b())
	files := map[string][]byte{
		"topology.json":         top,
		"relayepochs.json":      []byte(`{"items": [{}]}`),
		"blockquarantines.json": []byte(`{"items": []}`),
		"capture/bridge.pcap":   read("..", "..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade", "capture", "bridge.pcap"),
		"capture/bridge.stderr": []byte(tcpdumpStderr),
	}
	for _, ua := range []string{"ua-a", "ua-b"} {
		files[ua+"/out/sip.log"] = read("..", "sip", "testdata", "m13", ua, "sip.log")
		files[ua+"/out/exit-status"] = []byte("0\n")
		files[ua+"/out/rtp-out.tsv"] = read("..", "sip", "testdata", "media", "rtp-out.tsv")
		files[ua+"/out/rtp-in.tsv"] = read("..", "sip", "testdata", "media", "rtp-in.tsv")
	}
	for name, b := range files {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, ua := range []string{"ua-a", "ua-b"} {
		if err := wav.Write(filepath.Join(dir, ua, "out", "recv.wav"), 8000, make([]int16, 800)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "journals"), 0o755); err != nil {
		t.Fatal(err)
	}
	j, err := journal.Create(filepath.Join(dir, "journals", "relay-1.journal"), 1<<16)
	if err == nil {
		err = j.Reserve(1)
	}
	if err == nil {
		err = j.Append(journal.Record{Kind: journal.Reply, ID: "r1", Result: "ok"})
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestReadRun(t *testing.T) {
	dir := writeRun(t)
	r, err := readRun(dir, approved, "g0b")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Bridge) == 0 || r.BridgeStats.Frames != 4089 || r.BridgeStderr != tcpdumpStderr {
		t.Errorf("readRun() bridge %d datagrams, stats %+v, stderr %q", len(r.Bridge), r.BridgeStats, r.BridgeStderr)
	}
	if len(r.Epochs) != 1 || r.Topology.Kamailio.IP != topology.G0b().Kamailio.IP || r.Batch.Name != "g0b" {
		t.Errorf("readRun() epochs %v, Kamailio %v, batch %s", r.Epochs, r.Topology.Kamailio, r.Batch.Name)
	}
	if got := r.Journals["relay-1"]; len(got) != 1 || got[0].ID != "r1" || r.Journals["relay-2"] != nil {
		t.Errorf("readRun() journals %v, want relay-1's record r1 and none of relay-2", r.Journals)
	}
	if r.A.Name != "ua-a" || r.B.Name != "ua-b" || r.A.Play.Freq != 643 || r.B.Play.Freq != 1031 || len(r.A.SIP) == 0 || len(r.B.In) == 0 || len(r.A.WAV) != 800 {
		t.Errorf("readRun() UAs %s playing %+v, %s playing %+v", r.A.Name, r.A.Play, r.B.Name, r.B.Play)
	}

	for _, c := range []struct{ name, file, data, want string }{
		{"no rtp-in.tsv of ua-b", "ua-b/out/rtp-in.tsv", "", "rtp-in.tsv"},
		{"a broken capture", "capture/bridge.pcap", "x", "bridge.pcap: not a capture file"},
		{"a broken topology", "topology.json", "{", "unexpected end of JSON input"},
		{"a broken journal", "journals/relay-1.journal", "x", "relay-1's journal: journal: not a journal"},
	} {
		dir := writeRun(t)
		err := os.Remove(filepath.Join(dir, c.file))
		if c.data != "" {
			err = os.WriteFile(filepath.Join(dir, c.file), []byte(c.data), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := readRun(dir, approved, "g0b"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("readRun() with %s = %v, want an error with %q", c.name, err, c.want)
		}
	}
}

func TestReadRunMissing(t *testing.T) {
	names := []string{"topology.json", "relayepochs.json", "blockquarantines.json", "capture/bridge.pcap", "capture/bridge.stderr"}
	for _, ua := range []string{"ua-a", "ua-b"} {
		names = append(names, ua+"/out/exit-status", ua+"/out/sip.log", ua+"/out/recv.wav")
	}
	for _, name := range names {
		dir := writeRun(t)
		path := filepath.Join(dir, name)
		for _, c := range []struct {
			state string
			make  func() error
		}{{"empty", func() error { return os.Truncate(path, 0) }}, {"missing", func() error { return os.Remove(path) }}} {
			if err := c.make(); err != nil {
				t.Fatal(err)
			}
			if r, err := readRun(dir, approved, "g0b"); err != nil || strings.Join(r.Voids, "; ") != name+" missing or empty" {
				t.Errorf("readRun() with %s %s: voids %q (%v), want only it", name, c.state, r.Voids, err)
			}
		}
	}
}
