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
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// EvidenceInput is what Evidence reads: the run directory Dir of call c on
// Topology and the Session of its run.
type EvidenceInput struct {
	Dir      string
	Topology topology.Topology
	Call     Call
	Session  Session
}

// Evidence returns the run.json record of a G0a run.
func Evidence(in EvidenceInput) (runjson.Run, error) {
	var r runjson.Run
	files, err := evidenceFiles(in.Dir, in.Call)
	if err != nil {
		return r, err
	}
	r.Files = files
	have := map[runjson.ID]bool{}
	for _, f := range files {
		have[f.ID] = true
	}
	ref := func(id string) runjson.ID {
		if have[runjson.ID(id)] {
			return runjson.ID(id)
		}
		return ""
	}
	prefix := in.Topology.Network + "-"
	for _, c := range in.Session.Call.UAs {
		name := strings.TrimPrefix(c.Name, prefix)
		ua := runjson.UA{Name: runjson.Name(name), Host: runjson.Name(hostRole()), Image: runjson.ImageID(c.Image),
			Argv: append([]string{"pjsua"}, c.Argv...), WAV: ref(name + "-wav"), Log: ref(name + "-log"),
			Stdout: ref(name + "-stdout"), WAVPoll: ref(name + "-wav-poll")}
		// Only the log may be missing, as when pjsua was killed.
		if ua.WAV != "" && ua.Stdout != "" && ua.WAVPoll != "" {
			r.UAs = append(r.UAs, ua)
		}
	}
	for _, c := range in.Session.Setup.Containers {
		name := strings.TrimPrefix(c.Name, prefix)
		if slices.ContainsFunc(in.Topology.Relays, func(r topology.Relay) bool { return r.Name == name }) {
			r.Relays = append(r.Relays, runjson.Process{Name: runjson.Name(name), Host: runjson.Name(hostRole()),
				Image: runjson.ImageID(c.Image), Argv: c.Argv})
		}
	}
	return r, nil
}

// hostRole names the machine the run ran on by its role.
func hostRole() string { return "g0a-host" }

// RecFile is where pjsua records, which the image's wavpoll watches.
const RecFile = "/run/pjsua/rec.wav"

// evidenceFiles lists the files of run directory dir that a judgment reads
// and that exist, with their IDs and kinds.
func evidenceFiles(dir string, c Call) ([]runjson.File, error) {
	type entry struct{ id, kind, path string }
	var list []entry
	for _, ua := range []string{c.Caller, c.Callee} {
		list = append(list, entry{ua + "-wav", "wav", ua + "/out/rec.wav"}, entry{ua + "-log", "pjsua-log", ua + "/out/pjsua.log"},
			entry{ua + "-stdout", "pjsua-stdout", ua + "/out/stdout.log"}, entry{ua + "-wav-poll", "wav-poll", ua + "/out/wavpoll.txt"},
			entry{ua + "-tone", "tone", ua + "/in/tone.wav"})
	}
	list = append(list, entry{"bridge-pcap", "pcap", "capture/bridge.pcap"}, entry{"bridge-stderr", "tcpdump-stderr", "capture/tcpdump.stderr"},
		entry{"kamailio-cfg", "kamailio-cfg", "kamailio/g0.cfg"}, entry{"kamailio-sets", "kamailio-cfg", "kamailio/g0-sets.cfg"})
	logs, err := filepath.Glob(filepath.Join(dir, "logs", "*.log"))
	if err != nil {
		return nil, err
	}
	for _, l := range logs {
		base := filepath.Base(l)
		list = append(list, entry{strings.TrimSuffix(base, ".log") + "-log", "container-log", path.Join("logs", base)})
	}
	var files []runjson.File
	for _, e := range list {
		sum, n, err := hashFile(filepath.Join(dir, e.path))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files = append(files, runjson.File{ID: runjson.ID(e.id), Kind: runjson.FileKind(e.kind), Path: runjson.RelPath(e.path),
			SHA256: runjson.SHA256(sum), Bytes: n})
	}
	return files, nil
}

// hashFile returns the SHA-256 and size of a file.
func hashFile(name string) (string, int64, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), n, nil
}
