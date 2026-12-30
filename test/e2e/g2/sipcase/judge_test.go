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
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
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
	reply, _ := json.Marshal(queryRecord{Relay: "10.77.0.11:25001", CallID: "LUHlm1gOWpCN4Vz8NeM4LqwBasonmXYQ", Reply: read("..", "sip", "testdata", "m13", "query.bencode")})
	files := map[string][]byte{
		"topology.json":         top,
		"relayepochs.json":      []byte(`{"items": [{}]}`),
		"blockquarantines.json": []byte(`{"kind": "List", "items": []}`),
		"capture/bridge.pcap":   read("..", "..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade", "capture", "bridge.pcap"),
		"capture/bridge.stderr": []byte(tcpdumpStderr),
		"capture/relay.pcap":    read("..", "..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade", "capture", "tap-lm-worker-a.pcap"),
		"queries/queries.jsonl": append([]byte(`{"refused": "no offer"}`+"\n"), append(reply, '\n')...),
	}
	for _, ua := range []string{"ua-a", "ua-b"} {
		files[ua+"/out/sip.log"] = read("..", "sip", "testdata", "m13", ua, "sip.log")
		files[ua+"/out/exit-status"] = []byte("0\n")
		files[ua+"/out/rtp-out.tsv"] = read("..", "sip", "testdata", "media", "rtp-out.tsv")
		files[ua+"/out/rtp-in.tsv"] = read("..", "sip", "testdata", "media", "rtp-in.tsv")
	}
	probes := []byte("host boot-h 1 1\n") // every 10 ms over the fixture's call
	start := time.Date(2026, 12, 19, 3, 59, 59, 0, time.UTC).UnixNano()
	for i := range int64(4000) {
		at := start + i*10_000_000
		probes = fmt.Appendf(probes, "%d %d %d %d %d 0 0 boot-v 1 1\n", i, at, at+50_000, at+50_000, at+100_000)
	}
	files["clock/probe-ua-1.txt"], files["clock/probe-ua-2.txt"] = probes, probes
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
	if err := cmp.Or(j.Close(), os.Truncate(filepath.Join(dir, "journals", "relay-1.journal"), journal.Size)); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestReadRun(t *testing.T) {
	dir := writeRun(t)
	if err := os.WriteFile(filepath.Join(dir, "ua-b", "out", "exit-status"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := sip.ReadRun(dir, approved, "g0b")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Bridge) == 0 || r.BridgeStats.Frames != 4089 || r.BridgeStderr != tcpdumpStderr {
		t.Errorf("ReadRun() bridge %d datagrams, stats %+v, stderr %q", len(r.Bridge), r.BridgeStats, r.BridgeStderr)
	}
	if len(r.OnRelay) == 0 || len(r.OnRelay) == len(r.Bridge) {
		t.Errorf("ReadRun() relay.pcap %d datagrams, bridge.pcap %d", len(r.OnRelay), len(r.Bridge))
	}
	if len(r.Epochs) != 1 || r.Topology.Kamailio.IP != topology.G0b().Kamailio.IP || r.Batch.Name != "g0b" {
		t.Errorf("ReadRun() epochs %v, Kamailio %v, batch %s", r.Epochs, r.Topology.Kamailio, r.Batch.Name)
	}
	if got := r.Journals["relay-1"]; len(got) != 1 || got[0].ID != "r1" || len(r.Journals) != 1 {
		t.Errorf("ReadRun() journals %v, want relay-1's record r1 and none of relay-2", r.Journals)
	}
	if r.A.Name != "ua-a" || r.B.Name != "ua-b" || r.A.Play.Freq != 643 || r.B.Play.Freq != 1031 || len(r.A.SIP) == 0 || len(r.B.In) == 0 || len(r.A.WAV) != 800 {
		t.Errorf("ReadRun() UAs %s playing %+v, %s playing %+v", r.A.Name, r.A.Play, r.B.Name, r.B.Play)
	}
	if r.A.Exit != "0" || r.B.Exit != "1" {
		t.Errorf("ReadRun() exit statuses %q and %q, want 0 and 1", r.A.Exit, r.B.Exit)
	}
	if !r.A.Stopped.IsZero() || !r.B.Stopped.IsZero() {
		t.Errorf("ReadRun() without a stop: %v and %v, want zero", r.A.Stopped, r.B.Stopped)
	}
	if r.Clock <= 0 || r.Clock > 5*time.Millisecond || len(r.Unread) > 0 {
		t.Errorf("ReadRun() on the lab: clocks apart by %v, unread %q; want under 5 ms and none", r.Clock, r.Unread)
	}
	if err := os.RemoveAll(filepath.Join(dir, "clock")); err != nil {
		t.Fatal(err)
	}
	if r, err := sip.ReadRun(dir, approved, "g0a-podman"); err != nil || r.Clock != 0 || len(r.Unread) > 0 {
		t.Errorf("ReadRun() on kind without clock records: %v, unread %q, %v; want 0 and none", r.Clock, r.Unread, err)
	}
	if r, err := sip.ReadRun(dir, approved, "g0b"); err != nil || r.Clock < time.Hour || len(r.Unread) != 2 {
		t.Errorf("ReadRun() on the lab without clock records: %v, unread %q, %v; want no bound and both", r.Clock, r.Unread, err)
	}
}

// A relay's capture cut inside a record is read up to there and named.
func TestReadRunCutRelay(t *testing.T) {
	dir := writeRun(t)
	path := filepath.Join(dir, "capture", "relay.pcap")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, fi.Size()-1); err != nil {
		t.Fatal(err)
	}
	r, err := sip.ReadRun(dir, approved, "g0b")
	if err != nil || len(r.OnRelay) == 0 || len(r.Unread) != 1 || r.Unread["capture/relay.pcap"] != "ends inside a record" {
		t.Errorf("ReadRun() = %d datagrams on the relay, unread %q, %v; want some and relay.pcap cut", len(r.OnRelay), r.Unread, err)
	}
}

func TestReadRunStopped(t *testing.T) {
	dir := writeRun(t)
	if err := noteStop(dir, "ua-b"); err != nil {
		t.Fatal(err)
	}
	r, err := sip.ReadRun(dir, approved, "g0b")
	if since := time.Since(r.B.Stopped); err != nil || since < 0 || since > time.Minute || !r.A.Stopped.IsZero() || len(r.Unread) > 0 {
		t.Errorf("ReadRun() = stops %v and %v, unread %q (%v); want only ua-b's, now", r.A.Stopped, r.B.Stopped, r.Unread, err)
	}
	named := func(why string) {
		t.Helper()
		if obs, _, err := sip.ReadM13(dir, approved, "g0b"); err != nil || !strings.Contains(fmt.Sprint(obs[0].Reasons), why) {
			t.Errorf("ReadM13() = %v (%v), want %q in m13-sip", obs, err, why)
		}
	}
	named("the driver stopped ua-b at ")
	for _, data := range []string{"", "broken"} {
		if err := os.WriteFile(filepath.Join(dir, "ua-b", "stopped"), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		if r, err := sip.ReadRun(dir, approved, "g0b"); err != nil || r.Unread["ua-b/stopped"] == "" || !r.B.Stopped.IsZero() || len(r.Unread) != 1 {
			t.Errorf("ReadRun() with the time %q: unread %q (%v), want only ua-b/stopped", data, r.Unread, err)
		}
		named("ua-b/stopped: ")
	}
}

// TestReadRunUnread takes each file from a run, empties it and breaks it.
func TestReadRunUnread(t *testing.T) {
	names := []string{"topology.json", "relayepochs.json", "blockquarantines.json", "capture/bridge.pcap", "capture/bridge.stderr", "capture/relay.pcap", "journals/relay-1.journal", "clock/probe-ua-1.txt", "clock/probe-ua-2.txt"}
	for _, ua := range []string{"ua-a", "ua-b"} {
		for _, f := range []string{"exit-status", "sip.log", "recv.wav", "rtp-out.tsv", "rtp-in.tsv"} {
			names = append(names, ua+"/out/"+f)
		}
	}
	for _, name := range names {
		for _, state := range []string{"missing", "empty", "broken"} {
			dir := writeRun(t)
			path := filepath.Join(dir, name)
			// Reading a journal of its full size takes 0.2 s.
			if j := filepath.Join(dir, "journals", "relay-1.journal"); j != path {
				if err := os.Remove(j); err != nil {
					t.Fatal(err)
				}
			}
			want := "missing or empty"
			var err error
			switch state {
			case "missing":
				err = os.Remove(path)
			case "empty":
				err = os.Truncate(path, 0)
			default:
				err, want = os.WriteFile(path, []byte("broken"), 0o644), ""
			}
			if err != nil {
				t.Fatal(err)
			}
			tsv, statusOrStats := strings.HasSuffix(name, ".tsv"), strings.HasSuffix(name, "exit-status") || strings.HasSuffix(name, ".stderr")
			r, err := sip.ReadRun(dir, approved, "g0b")
			why, unread := r.Unread[name]
			switch {
			// These files may be empty, a relay may have no journal and a
			// run no relay.pcap, and the judges read what sipua and
			// tcpdump left.
			case state == "empty" && tsv, state != "broken" && (strings.HasSuffix(name, ".journal") || name == "capture/relay.pcap"), state == "broken" && statusOrStats:
				if err != nil || len(r.Unread) > 0 {
					t.Errorf("ReadRun() with %s %s: unread %q (%v), want none", name, state, r.Unread, err)
				}
			case err != nil || !unread || len(r.Unread) != 1 || !tsv && !strings.Contains(why, want) || strings.Contains(why, dir):
				t.Errorf("ReadRun() with %s %s: unread %q (%v), want only it, for %q and without the run's path", name, state, r.Unread, err, want)
			}
		}
	}
}

func TestJudgeUnread(t *testing.T) {
	for _, c := range []struct{ name, file, data, want string }{
		{"no topology", "topology.json", "", "missing or empty"},
		{"a topology without UAs", "topology.json", "{}", "ua-a"},
		{"no capture", "capture/bridge.pcap", "", "missing or empty"},
		{"a broken capture", "capture/bridge.pcap", "xxxxx", "/capture/bridge.pcap: "},
		{"no statistics", "capture/bridge.stderr", "", "missing or empty"},
		{"a cut journal", "journals/relay-1.journal", "DRAVOIPJ", "cut short"},
	} {
		dir := writeRun(t)
		if err := os.WriteFile(filepath.Join(dir, c.file), []byte(c.data), 0o644); err != nil {
			t.Fatal(err)
		}
		r, err := sip.ReadRun(dir, approved, "g0b")
		why := r.Unread[c.file]
		if err != nil || !strings.Contains(why, c.want) || strings.Contains(why, dir) {
			t.Errorf("ReadRun() with %s: %s %q (%v); want %q and no path of the run", c.name, c.file, why, err, c.want)
		}
		var stdout strings.Builder
		code := run(t.Context(), []string{"judge", "-oracle", approved, "-env", "g0b", "m13", dir}, &stdout, io.Discard)
		if code != 1 || !strings.Contains(stdout.String(), "m13-sip: holds\n") || !strings.Contains(stdout.String(), "observation-requirement/m13-ng: "+c.file+": ") {
			t.Errorf("judge with %s: exit %d, %q; want 1, m13-sip judged and m13-ng void", c.name, code, stdout.String())
		}
	}
}

func TestReadRunJournal(t *testing.T) {
	dir := writeRun(t)
	if err := os.Truncate(filepath.Join(dir, "journals", "relay-1.journal"), 0); err != nil {
		t.Fatal(err)
	}
	if r, err := sip.ReadRun(dir, approved, "g0b"); err != nil || len(r.Journals) > 0 {
		t.Errorf("ReadRun() with an empty journal: journals %v (%v), want none", r.Journals, err)
	}

	// One cut after a whole record reads without an error.
	dir = writeRun(t)
	path := filepath.Join(dir, "journals", "relay-1.journal")
	if err := os.Truncate(path, 1<<16); err != nil {
		t.Fatal(err)
	}
	if rs, err := journal.Records(path); err != nil || len(rs) != 1 {
		t.Fatalf("Records of the cut journal = %v (%v), want 1 record", rs, err)
	}
	if r, err := sip.ReadRun(dir, approved, "g0b"); err != nil || r.Unread["journals/relay-1.journal"] != "cut short" || len(r.Journals) > 0 {
		t.Errorf("ReadRun() with a cut journal: unread %q, journals %v (%v), want it cut short and none", r.Unread, r.Journals, err)
	}
}

func TestJudge(t *testing.T) {
	dir := writeRun(t)
	for _, c := range []struct {
		name, kase, quarantines, want string
	}{
		{"m13", "m13", `{"kind": "List", "items": []}`, "m13-sip: holds, m13-ng: fail, m13-media: fail, m13-query: holds, m13-block: holds"},
		{"m13 quarantined", "m13", `{"kind": "List", "items": [{}]}`, "m13-sip: holds, m13-ng: fail, m13-media: fail, m13-query: holds, m13-block: fail"},
		{"m13 quarantined, list without a kind", "m13", `{"items": [{}]}`, "m13-sip: holds, m13-ng: fail, m13-media: fail, m13-query: holds, m13-block: fail"},
		{"m13 no quarantine list", "m13", `{}`, "m13-sip: holds, m13-ng: fail, m13-media: fail, m13-query: holds, m13-block: void"},
		{"m19", "m19", `{"kind": "List", "items": []}`, "m19-sip: holds, m19-ng: fail, m19-media: fail, m19-query: holds, m19-block: holds, m19-gate: void, m19-image: void"},
		{"ng15", "ng15", `{"kind": "List", "items": []}`, "ng15-sip: holds, ng15-ng: fail, ng15-media: fail, ng15-query: holds, ng15-block: holds, ng15-gate: void, ng15-image: void"},
		{"ng14", "ng14", `{"kind": "List", "items": []}`, "ng14-sip: fail, ng14-ng: fail, ng14-media: fail, ng14-query: holds, ng14-block: holds"},
		{"m09 change", "m09-change", `{"kind": "List", "items": []}`, "m09-sip: fail, m09-ng: fail, m09-media: fail, m09-query: void, m09-block: holds, m09-incarnation: void"},
		{"m09 refused", "m09-refused", `{"kind": "List", "items": []}`, "m09-sip: fail, m09-ng: fail, m09-media: fail, m09-query: void, m09-block: holds, m09-incarnation: void"},
		{"m09 refused, no quarantine list", "m09-refused", `{}`, "m09-sip: fail, m09-ng: fail, m09-media: fail, m09-query: void, m09-block: void, m09-incarnation: void"},
		{"m09 restart", "m09-restart", `{"kind": "List", "items": []}`, "m09-sip: fail, m09-ng: fail, m09-media: fail, m09-query: void, m09-block: holds, m09-incarnation: void, m09-restart: void"},
		{"ng13", "ng13", `{"kind": "List", "items": []}`, "ng13-sip: fail, ng13-ng: void, ng13-media: fail, ng13-block: holds"},
		{"m09", "m09", `{"kind": "List", "items": []}`, "m09-direction: fail, m09-refused: fail, m09-ng: void, m09-media: fail, m09-block: holds"},
		{"m06-long", "m06-long", `{"kind": "List", "items": []}`, "m06-media: fail, m06-block: holds"},
		{"m06-hold", "m06-hold", `{"kind": "List", "items": []}`, "m06-resume: fail, m06-media: fail, m06-block: holds"},
		{"ng13 quarantined", "ng13", `{"kind": "List", "items": [{}]}`, "ng13-sip: fail, ng13-ng: void, ng13-media: fail, ng13-block: fail"},
	} {
		if err := os.WriteFile(filepath.Join(dir, "blockquarantines.json"), []byte(c.quarantines), 0o644); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr strings.Builder
		code := run(t.Context(), []string{"judge", "-oracle", approved, "-env", "g0b", c.kase, dir}, &stdout, &stderr)
		var got []string
		for line := range strings.Lines(stdout.String()) {
			if !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "note: ") {
				got = append(got, strings.TrimSuffix(line, "\n"))
			}
		}
		if code != 1 || strings.Join(got, ", ") != c.want {
			t.Errorf("%s: exit %d, observations %q, stderr %q; want 1 and %q", c.name, code, got, stderr.String(), c.want)
		}
		// Of M09's variants only m09-refused has four re-INVITEs.
		if why := "ua-a sent re-INVITEs [2 3], want 4\n"; strings.Contains(stdout.String(), why) != (c.kase == "m09-refused") {
			t.Errorf("%s: %q; want %q of m09-refused alone", c.name, stdout.String(), why)
		}
	}
}

func TestJudgeUnapprovedOracle(t *testing.T) {
	var stdout, stderr strings.Builder
	code := run(t.Context(), []string{"judge", "-oracle", "x", "-env", "g0b", "ng13", writeRun(t)}, &stdout, &stderr)
	if code != 1 || stdout.String() != "" || !strings.HasPrefix(stderr.String(), "sipcase: judge: ") {
		t.Errorf("judge exit %d, %q, stderr %q; want 1 and only an error", code, stdout.String(), stderr.String())
	}
}

func TestJudgeQueries(t *testing.T) {
	dir := writeRun(t)
	queries := filepath.Join(dir, "queries", "queries.jsonl")
	b, err := os.ReadFile(queries)
	if err != nil {
		t.Fatal(err)
	}
	_, good, _ := strings.Cut(string(b), "\n")
	const noReply = "\nm13-query: void\n\tobservation-requirement/m13-query: no reply to a query of the call at 10.77.0.11:25001\n"
	const broken = "\nm13-query: void\n\tobservation-requirement/m13-query: queries/queries.jsonl: line "
	for _, c := range []struct{ name, queries, want string }{
		{"a refused query, then the call's", string(b), "\nm13-query: holds\n"},
		{"no queries.jsonl", "", noReply},
		{"only a refused query", `{"refused": "no offer"}` + "\n", noReply},
		{"a query with no outcome", `{"relay": "10.77.0.11:25001", "callID": "LUHlm1gOWpCN4Vz8NeM4LqwBasonmXYQ"}` + "\n", noReply},
		{"refused, with a reply", strings.Replace(good, "{", `{"refused": "no offer", `, 1), noReply},
		{"an error, with a reply", strings.Replace(good, "{", `{"error": "exit 1", `, 1), noReply},
		{"another call's", strings.Replace(good, "LUHlm1gO", "LUHlm1gP", 1), noReply},
		{"the other relay's", strings.Replace(good, "10.77.0.11", "10.77.0.12", 1), noReply},
		{"a broken line", "{\n" + good, broken + "1: "},
		{"a broken line after the call's", good + "{\n", broken + "2: "},
		{"the call's cut short", strings.TrimSuffix(good, "\n"), broken + "1: no newline"},
	} {
		err := os.Remove(queries)
		if c.queries != "" {
			err = os.WriteFile(queries, []byte(c.queries), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
		var stdout strings.Builder
		code := run(t.Context(), []string{"judge", "-oracle", approved, "-env", "g0b", "m13", dir}, &stdout, io.Discard)
		if code != 1 || !strings.Contains(stdout.String(), c.want) {
			t.Errorf("%s: judge exit %d, %q; want 1 and %q", c.name, code, stdout.String(), c.want)
		}
	}
}

func TestReport(t *testing.T) {
	holds := g1.NewObservation("x-sip", nil, nil)
	for _, c := range []struct {
		name  string
		obs   []g1.Observation
		notes []string
		code  int
		out   string
	}{
		{"all hold", []g1.Observation{holds}, []string{"a branch delete"}, 0, "x-sip: holds\nnote: a branch delete\n"},
		{"one void", []g1.Observation{holds, g1.NewObservation("x-ng", nil, []string{"no BYE"})}, nil, 1,
			"x-sip: holds\nx-ng: void\n\tobservation-requirement/x-ng: no BYE\n"},
	} {
		var out strings.Builder
		if code := report(&out, c.obs, c.notes); code != c.code || out.String() != c.out {
			t.Errorf("%s: report() = %d, %q; want %d, %q", c.name, code, out.String(), c.code, c.out)
		}
	}
}

// TestReadCall reads the call of a run whose UAs had others beside it.
func TestReadCall(t *testing.T) {
	dir := writeRun(t)
	whole, err := sip.ReadRun(dir, approved, "g0b")
	if err != nil {
		t.Fatal(err)
	}
	id := ""
	for _, u := range whole.Bridge {
		if m, err := sipmsg.Parse(u.Payload); err == nil {
			id = m.CallID
		}
	}
	// sipua -calls writes the files of a call into out/call, and splitCalls
	// moves them.
	call := filepath.Join("other", "calls", "call")
	for _, ua := range []string{"ua-a", "ua-b"} {
		out := filepath.Join(dir, "other", ua, "out")
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "exit-status"), []byte("1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(dir, ua, "out"), filepath.Join(out, "call")); err != nil {
			t.Fatal(err)
		}
	}
	if err := splitCalls(filepath.Join(dir, "other"), "ua-a", "ua-b"); err != nil {
		t.Fatal(err)
	}
	steps := filepath.Join(dir, call, "ua-a", "out", "steps.jsonl")
	for _, tc := range []struct {
		steps  string
		bridge int
		unread string
	}{
		{steps: `{"id": "call", "action": "invite", "callID": "` + id + `"}`, bridge: len(whole.Bridge)},
		{steps: `{"id": "call", "action": "invite", "callID": "another"}`, bridge: len(whole.Bridge) - sipOf(whole.Bridge)},
		{steps: `{"id": "bye", "action": "bye"}`, unread: "no invite step with a Call-ID"},
	} {
		if err := os.WriteFile(steps, []byte(tc.steps+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r, err := sip.ReadCall(dir, call, "ua-a", "ua-b", approved, "g0b")
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Bridge) != tc.bridge || !strings.Contains(r.Unread["capture/bridge.pcap"], tc.unread) || tc.unread == "" && len(r.Unread) != 0 {
			t.Errorf("ReadCall() with steps %s: %d datagrams, unread %q; want %d and %q", tc.steps, len(r.Bridge), r.Unread, tc.bridge, tc.unread)
		}
		if r.A.Play.UA != "ua-a/call" || r.B.Play.UA != "ua-b/call" {
			t.Errorf("ReadCall() has the play files of %s and %s, want ua-a/call and ua-b/call", r.A.Play.UA, r.B.Play.UA)
		}
		if r.A.Exit != "0" || r.B.Exit != "0" {
			t.Errorf("ReadCall() has the exit statuses %q and %q, want 0 of the call's own", r.A.Exit, r.B.Exit)
		}
		if len(r.A.SIP) == 0 || len(r.B.In) == 0 || r.Clock != whole.Clock {
			t.Errorf("ReadCall() has %d lines of ua-a's sip.log, %d packets to ua-b and clock %v, want those of the call", len(r.A.SIP), len(r.B.In), r.Clock)
		}
	}
	// sipcase lab without -calls leaves its one call in its own directory.
	if r, err := sip.ReadCall(dir, "held", "ua-a", "ua-b", approved, "g0b"); err != nil || r.A.Play.UA != "ua-a" || r.B.Play.UA != "ua-b" {
		t.Errorf("ReadCall() of a run's one call has the play files of %s and %s, %v; want ua-a and ua-b", r.A.Play.UA, r.B.Play.UA, err)
	}
}

// sipOf counts the SIP messages in udps.
func sipOf(udps []capture.UDP) (n int) {
	for _, u := range udps {
		if _, err := sipmsg.Parse(u.Payload); err == nil {
			n++
		}
	}
	return n
}
