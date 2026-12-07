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

package g0a

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// evidenceRunDir is goodRunDir with the other files a run leaves.
func evidenceRunDir(t *testing.T) string {
	t.Helper()
	dir := goodRunDir(t, plainReply)
	for _, d := range []string{"kamailio", "ua-a/in", "ua-b/in"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, s := range map[string]string{
		"ua-a/out/wavpoll.txt": "1 2 -1\n3 4 44\n", "ua-b/out/wavpoll.txt": "1 2 -1\n",
		"ua-a/in/tone.wav": "tone a", "ua-b/in/tone.wav": "tone b",
		"kamailio/g0.cfg": string(kamailio.G0), "kamailio/g0-sets.cfg": "sets\n",
		"logs/kamailio-check.log": "config file ok\n", "logs/dravoip-g0a-relay-1.log": "Startup complete\n",
	} {
		writeFile(t, dir, name, s)
	}
	return dir
}

func evidence(t *testing.T, dir string, s Session) runjson.Run {
	t.Helper()
	r, err := Evidence(EvidenceInput{Dir: dir, Topology: topology.G0a(), Call: m01, Session: s})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestEvidenceFiles(t *testing.T) {
	dir := evidenceRunDir(t)
	r := evidence(t, dir, Session{})
	want := map[string]string{
		"ua-a-wav": "ua-a/out/rec.wav", "ua-a-log": "ua-a/out/pjsua.log", "ua-a-stdout": "ua-a/out/stdout.log",
		"ua-a-wav-poll": "ua-a/out/wavpoll.txt", "ua-a-tone": "ua-a/in/tone.wav",
		"ua-b-wav": "ua-b/out/rec.wav", "ua-b-log": "ua-b/out/pjsua.log", "ua-b-stdout": "ua-b/out/stdout.log",
		"ua-b-wav-poll": "ua-b/out/wavpoll.txt", "ua-b-tone": "ua-b/in/tone.wav",
		"bridge-pcap": "capture/bridge.pcap", "bridge-stderr": "capture/tcpdump.stderr",
		"kamailio-cfg": "kamailio/g0.cfg", "kamailio-sets": "kamailio/g0-sets.cfg",
		"kamailio-check-log": "logs/kamailio-check.log", "dravoip-g0a-relay-1-log": "logs/dravoip-g0a-relay-1.log",
		"dravoip-g0a-kamailio-log": "logs/dravoip-g0a-kamailio.log",
	}
	kinds := map[string]runjson.FileKind{"wav": "wav", "log": "pjsua-log", "stdout": "pjsua-stdout", "poll": "wav-poll",
		"tone": "tone", "pcap": "pcap", "stderr": "tcpdump-stderr", "cfg": "kamailio-cfg", "sets": "kamailio-cfg"}
	if len(r.Files) != len(want) {
		t.Errorf("%d files, want %d: %+v", len(r.Files), len(want), r.Files)
	}
	for _, f := range r.Files {
		if want[string(f.ID)] != string(f.Path) {
			t.Errorf("file %s at %s, want %q", f.ID, f.Path, want[string(f.ID)])
		}
		kind := kinds[string(f.ID)[strings.LastIndex(string(f.ID), "-")+1:]]
		if strings.HasPrefix(string(f.Path), "logs/") {
			kind = "container-log"
		}
		if f.Kind != kind {
			t.Errorf("file %s is a %s, want %s", f.ID, f.Kind, kind)
		}
		out, err := exec.Command("sha256sum", filepath.Join(dir, string(f.Path))).Output()
		info, serr := os.Stat(filepath.Join(dir, string(f.Path)))
		if err != nil || serr != nil || string(f.SHA256) != strings.Fields(string(out))[0] || f.Bytes != info.Size() {
			t.Errorf("file %s: sha256 %s, %d bytes; sha256sum says %q (%v), stat %v", f.ID, f.SHA256, f.Bytes, out, err, serr)
		}
	}
}
