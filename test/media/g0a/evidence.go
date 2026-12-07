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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// EvidenceInput is what Evidence reads: the run directory Dir of call c on
// Topology, the Session of its run and the Runtime it ran on.
type EvidenceInput struct {
	Dir      string
	Topology topology.Topology
	Call     Call
	Session  Session
	Runtime  *containers.Runtime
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
	if c := captureRecord(in); c != nil {
		r.Captures = []runjson.Capture{*c}
	}
	return r, nil
}

// hostRole names the machine the run ran on by its role.
func hostRole() string { return "g0a-host" }

var (
	tcpdumpCaptured    = regexp.MustCompile(`(?m)^[0-9]+ packets? captured$`)
	tcpdumpByInterface = regexp.MustCompile(`(?m)^([0-9]+) packets? dropped by interface$`)
	tcpdumpLinkType    = regexp.MustCompile(`link-type (\S+)`)
)

// captureRecord returns the record of the bridge capture, or nil if the
// run left too little for a valid one: no capture, stderr or promisc
// reading.
func captureRecord(in EvidenceInput) *runjson.Capture {
	cr := in.Session.Setup.Capture
	pcap := filepath.Join(in.Dir, "capture/bridge.pcap")
	stderr, err := os.ReadFile(filepath.Join(in.Dir, "capture/tcpdump.stderr"))
	_, st, rerr := capture.ReadUDP(pcap)
	promisc := promiscSamples(filepath.Join(in.Dir, promiscFile))
	if cr.Start.IsZero() || err != nil || rerr != nil || len(promisc) == 0 {
		return nil
	}
	c := &runjson.Capture{ID: "bridge", Host: runjson.Name(hostRole()), Netns: "rootless-netns", Interface: in.Session.Setup.Bridge,
		Tcpdump: cr.Tcpdump, Libpcap: cr.Libpcap, Snaplen: int(st.Snaplen),
		Start: cr.Start, End: cr.End, Stderr: string(stderr), Stop: runjson.CaptureStop{Signal: "none", ExitCode: -1},
		TailComplete: !st.IncompleteTail, StatsPrinted: tcpdumpCaptured.Match(stderr), Promisc: promisc,
		PCAP: "bridge-pcap", StderrFile: "bridge-stderr"}
	// libpcap's name, as run.json wants; st.LinkType is gopacket's.
	if m := tcpdumpLinkType.FindSubmatch(stderr); m != nil {
		c.LinkType = runjson.LinkType(m[1])
	}
	if in.Runtime != nil && in.Runtime.Name == "docker" {
		c.Netns = "host"
	}
	for _, a := range cr.Argv {
		c.ImmediateMode = c.ImmediateMode || slices.Contains(strings.Fields(a), "--immediate-mode")
	}
	if !cr.SignalAt.IsZero() {
		c.Stop.Signal, c.Stop.At = "SIGINT", &cr.SignalAt
	}
	// down writes it once tcpdump has exited.
	if b, err := os.ReadFile(filepath.Join(in.Dir, "capture/tcpdump.exit")); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			c.Stop.ExitCode = n
		}
	}
	// The drop counts are part of the statistics tcpdump printed.
	if m := kernelDrops.FindSubmatch(stderr); m != nil && c.StatsPrinted {
		n, _ := strconv.Atoi(string(m[1]))
		c.KernelDrops = &n
	}
	// tcpdump prints this count only when it is not 0, so null here is 0.
	if m := tcpdumpByInterface.FindSubmatch(stderr); m != nil && c.StatsPrinted {
		n, _ := strconv.Atoi(string(m[1]))
		c.DroppedByInterface = &n
	}
	if n, err := readTxDropped(in.Dir); err == nil {
		c.TxDropped = &runjson.TxDropped{Before: n[0], After: n[1], Stats: "bridge-link-stats-before"}
	}
	if at, ok, err := capture.LastRecordTime(pcap); err == nil && ok {
		at = utc(at)
		c.LastPacketAt = &at
	}
	return c
}

// promiscSamples reads the on and off lines of a promisc file.
func promiscSamples(name string) []runjson.PromiscSample {
	b, _ := os.ReadFile(name)
	var out []runjson.PromiscSample
	for l := range strings.Lines(string(b)) {
		at, v, _ := strings.Cut(strings.TrimSpace(l), " ")
		t, err := time.Parse(time.RFC3339Nano, at)
		if err == nil && (v == "on" || v == "off") {
			out = append(out, runjson.PromiscSample{At: utc(t), On: v == "on"})
		}
	}
	return out
}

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
		entry{"bridge-promisc", "promisc", promiscFile}, entry{"bridge-link-stats-before", "link-stats", linkStatsFiles[0]},
		entry{"bridge-link-stats-after", "link-stats", linkStatsFiles[1]},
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
