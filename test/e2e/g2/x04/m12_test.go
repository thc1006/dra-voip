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

package x04

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
)

// writeRun writes a run directory of M12's driver with the node's event
// log of record, one replayed request and, unless nil, the journal of the
// new relay's gate.
func writeRun(t *testing.T, record []events.Event, ng []journal.Record) string {
	t.Helper()
	dir := t.TempDir()
	var log bytes.Buffer
	log.WriteString("level=INFO msg=\"node started\"\n")
	for _, e := range record {
		b, _ := json.Marshal(e)
		log.WriteString(events.Prefix + string(b) + "\n")
	}
	for name, b := range map[string][]byte{
		"node-worker-a-node-1.log": log.Bytes(),
		"slices.json":              []byte(twoBlocks),
		"handover.json":            []byte(`{"block": "b-1", "new": "c", "call": "call-c", "old": "` + claimA + `", "oldEpoch": "` + epochA + `"}`),
		"claims.json":              []byte(`{"c": "c"}`),
		"replies.jsonl":            []byte(replies(refusal(claimA, epochA), "offer", "answer", "delete")),
		"replay.exit":              []byte("0\n"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if ng != nil {
		writeJournal(t, filepath.Join(dir, "journal-worker-a-c.ng.journal"), ng)
	}
	return dir
}

// replies is ngsend's record of the requests cmds, each with reply after
// its cookie, or with none when reply is empty.
func replies(reply string, cmds ...string) string {
	var out strings.Builder
	for i, cmd := range cmds {
		rec := map[string][]byte{"sent": fmt.Appendf(nil, "c%d d7:command%d:%se", i, len(cmd), cmd)}
		if reply != "" {
			rec["reply"] = fmt.Appendf(nil, "c%d %s", i, reply)
		}
		b, _ := json.Marshal(rec)
		out.WriteString(string(b) + "\n")
	}
	return out.String()
}

// refusal is the gate's reply to a request with the keys of another relay.
func refusal(claim, epoch string) string {
	why := fmt.Sprintf("claim %s, epoch %s not this gate's", claim, epoch)
	return fmt.Sprintf("d6:result5:error12:error-reason%d:%se", len(why), why)
}

// writeJournal writes a gate journal of records at path.
func writeJournal(t *testing.T, path string, records []journal.Record) {
	t.Helper()
	j, err := journal.Create(path, 1<<16)
	if err == nil {
		err = j.Reserve(len(records))
	}
	for _, r := range records {
		err = errors.Join(err, j.Append(r))
	}
	if err = errors.Join(err, j.Close(), os.Truncate(path, journal.Size)); err != nil {
		t.Fatal(err)
	}
}

// callC is the new relay's journal of call c alone.
var callC = []journal.Record{
	{Kind: journal.Request, ID: "r1", CallID: "call-c", FromTag: "f"},
	{Kind: journal.Reply, ID: "r1", CallID: "call-c", Result: "ok"},
}

func TestJudgeM12(t *testing.T) {
	t.Parallel()
	cleaning := ev{"p1", 10, "block-state", map[string]string{"block": "b-1", "to": "Cleaning"}}
	available := ev{"p1", 50, "block-state", map[string]string{"block": "b-1", "to": "Available"}}
	prepared := ev{"p1", 60, "prepare-result", map[string]string{"claim": "c", "cdiID": "dra.voip/endpoint=c"}}
	authorized := ev{"p1", 70, "authorize-result", map[string]string{"claim": "c", "result": "OK"}}
	for _, tc := range []struct {
		name, want, reason string
		record             []events.Event
	}{
		{"handed over", "holds", "", record(cleaning, available, prepared, authorized)},
		{"prepared early", "fail", "before b-1 was Available again", record(cleaning, ev{"p1", 40, "prepare-result", map[string]string{"claim": "c", "cdiID": "dra.voip/endpoint=c"}}, available, authorized)},
		{"not taken over", "void", "observation-requirement/x04-order: the record has no Prepare of claim c that succeeded " +
			"observation-requirement/x04-order: the record has no AuthorizeStart of claim c that succeeded", record(cleaning, available)},
		{"node restarted without a stop", "void", "process p1 wrote no stop event", record(cleaning, available,
			ev{"p2", 60, "prepare-result", map[string]string{"claim": "c", "cdiID": "dra.voip/endpoint=c"}},
			ev{"p2", 70, "authorize-result", map[string]string{"claim": "c", "result": "OK"}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs, err := JudgeM12(writeRun(t, tc.record, callC))
			if err != nil || len(obs) != 9 || obs[1].Kind != "x04-order" || string(obs[1].Result) != tc.want {
				t.Fatalf("JudgeM12() = %+v, %v; want x04-order %s", obs, err, tc.want)
			}
			if got := fmt.Sprint(obs[1].Reasons); !strings.Contains(got, tc.reason) {
				t.Errorf("reasons = %s, want one with %q", got, tc.reason)
			}
		})
	}
}

func TestJudgeM12Topology(t *testing.T) {
	dir := writeRun(t, nil, callC)
	if err := os.WriteFile(filepath.Join(dir, "slices.json"), []byte(`{"items": [`+slice("dra.voip", "worker-a", "10.77.0.11", 4)+`]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	obs, err := JudgeM12(dir)
	if err != nil || len(obs) != 9 || obs[0].Kind != "x04-topology" || obs[0].Result != "void" {
		t.Errorf("JudgeM12() with one block = %+v, %v; want x04-topology void", obs, err)
	}
}

// TestJudgeM12NoRecord has no event of the node, in its only log or in a
// second one, and a journal with another call.
func TestJudgeM12NoRecord(t *testing.T) {
	t.Parallel()
	ng := append(slices.Clone(callC), journal.Record{Kind: journal.Request, ID: "r2", CallID: "call-a", FromTag: "f"})
	for _, file := range []string{"node-worker-a-node-1.log", "node-worker-a-node-2.log"} {
		for _, log := range []string{"", events.Prefix + "{\n"} {
			dir := writeRun(t, nil, ng)
			if err := os.WriteFile(filepath.Join(dir, file), []byte(log), 0o644); err != nil {
				t.Fatal(err)
			}
			obs, err := JudgeM12(dir)
			if err != nil || obs[1].Kind != "x04-order" || obs[1].Result != "void" || obs[2].Kind != "m12-journal-clean" || obs[2].Result != "fail" {
				t.Errorf("JudgeM12() with %s %q = %+v, %v; want x04-order void and m12-journal-clean fail", file, log, obs, err)
			}
		}
	}
}

func TestJudgeM12BadFiles(t *testing.T) {
	for _, tc := range []struct {
		name, file, content string
	}{
		{"no handover", "handover.json", ""},
		{"handover not JSON", "handover.json", "{"},
		{"handover without block", "handover.json", `{"new": "c", "call": "call-c"}`},
		{"handover without claim", "handover.json", `{"block": "b-1", "call": "call-c"}`},
		{"handover without A's claim", "handover.json", `{"block": "b-1", "new": "c", "call": "call-c", "oldEpoch": "e"}`},
		{"handover without A's epoch", "handover.json", `{"block": "b-1", "new": "c", "call": "call-c", "old": "a"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, callC)
			path := filepath.Join(dir, tc.file)
			err := os.Remove(path)
			if err == nil && tc.content != "" {
				err = os.WriteFile(path, []byte(tc.content), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			if obs, err := JudgeM12(dir); err == nil || tc.content == "" && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("JudgeM12() = %+v, %v; want an error", obs, err)
			}
		})
	}
}

// TestJudgeM12NoCall has a driver that stopped before it wrote call c's
// Call-ID. Another call that C's gate took is a violation then too.
func TestJudgeM12NoCall(t *testing.T) {
	t.Parallel()
	kinds := []string{"x04-topology", "x04-order", "m12-journal-clean", "m12-replay-sent", "m12-refused", "m12-backend-clean", "m12-c-unaffected", "m12-c-audio", "m12-c-gaps"}
	epoch := func(e string) string {
		return fmt.Sprintf(`{"type": "ADDED", "object": {"spec": {"claimUID": "c", "epoch": %q}}}`+"\n", e)
	}
	ofC := func(msgs ...string) []capture.TCP {
		segs := backendConn(40000, 26400, ngOf(epochA+"-1", "offer", "call-a"))
		return append(segs, backendConn(40002, 26400, append([]string{ngOf(epochC+"-1", "offer", "call-c")}, msgs...)...)...)
	}
	ofA := []journal.Record{{Kind: journal.Request, ID: "a1", CallID: "call-a", FromTag: "f"}}
	sent, _ := json.Marshal(map[string][]byte{"sent": []byte(ngOf(epochA+"-9", "delete", "call-a"))})
	for _, tc := range []struct {
		name, replies, epochs, fail string
		segs                        []capture.TCP
		ng                          []journal.Record
	}{
		{"nothing wrong", "", "", "", ofC(ngOf(epochC+"-2", "delete", "call-c")), callC},
		{"a delete accepted", replies("d6:result2:oke", "delete"), "", "m12-refused", ofC(), callC},
		{"a's gate sends after C's", "", "", "m12-backend-clean", append(ofC(), backendConn(40006, 26400, ngOf(epochA+"-3", "offer", "call-a"))...), callC},
		{"a's delete sent on without a reply", string(sent) + "\n", "", "m12-backend-clean", ofC(ngOf(epochC+"-2", "delete", "call-a")), callC},
		{"only a's delete sent on", string(sent) + "\n", "", "m12-backend-clean", backendConn(40002, 26400, ngOf(epochC+"-2", "delete", "call-a")), callC},
		{"a's call too in C's journal", "", "", "m12-journal-clean", ofC(), append(slices.Clone(callC), ofA...)},
		{"only a's replayed call in C's journal", string(sent) + "\n", "", "m12-journal-clean", ofC(), ofA},
		{"two epochs of C", "", epoch("e2"), "m12-c-unaffected", ofC(), callC},
	} {
		dir := writeRun(t, nil, tc.ng)
		for name, content := range map[string]string{
			"handover.json":               fmt.Sprintf(`{"block": "b-1", "new": "c", "old": %q, "oldEpoch": %q}`, claimA, epochA),
			"replies.jsonl":               replies(refusal(claimA, epochA), "offer", "answer", "delete") + tc.replies,
			"watch-relayepochs.json":      epoch("e1") + tc.epochs,
			"endpointownerships.json":     `{"items": [{"spec": {"blocks": [{"name": "b-1", "relayBackend": {"port": 26400}}]}}]}`,
			"capture/relay-worker-a.json": wholeStop,
		} {
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, name): content})
		}
		writeTCP(t, filepath.Join(dir, "capture", "relay-worker-a.pcap"), tc.segs, false)
		obs, err := JudgeM12(dir)
		if err != nil || len(obs) != len(kinds) {
			t.Errorf("JudgeM12() with %s = %+v, %v; want %d rows", tc.name, obs, err, len(kinds))
			continue
		}
		for i, o := range obs {
			lacks := slices.Contains([]string{"m12-journal-clean", "m12-backend-clean", "m12-c-unaffected"}, o.Kind)
			if o.Kind != kinds[i] || (o.Result == "fail") != (o.Kind == tc.fail) || lacks && !strings.Contains(fmt.Sprint(o.Reasons), noCall) {
				t.Errorf("JudgeM12() with %s has the row %+v; want %s, and a fail only of %q", tc.name, o, kinds[i], tc.fail)
			}
		}
	}
}

// TestJudgeM12Missed has a driver that stopped because relay C did not get
// A's block, also before handover.json named all.
func TestJudgeM12Missed(t *testing.T) {
	t.Parallel()
	oneBlock := `{"items": [` + slice("dra.voip", "worker-a", "10.77.0.11", 4) + `]}`
	for _, tc := range []struct {
		name, missed, want string
		files              map[string]string
		rows               int
	}{
		{"every name", "cluster: relay-c did not take block 1, b-1\n", "fail relay-c did not take block 1", nil, 10},
		{"no claim of C", "cluster: relay-b took relay-a's block\n", "fail relay-b took", map[string]string{"handover.json": `{"block": "b-1", "old": "a", "oldEpoch": "e"}`}, 3},
		{"no epoch of A", "cluster: relay-a has no RelayEpoch\n", "fail relay-a has no", map[string]string{"handover.json": `{"block": "b-1", "new": "c", "old": "a"}`}, 3},
		{"one block", "cluster: relay-c did not take block 1, b-1\n", "void x04-topology does not hold beside", map[string]string{"slices.json": oneBlock}, 10},
		{"an empty missed.txt", "", "void missed.txt is empty", nil, 10},
	} {
		dir := writeRun(t, nil, callC)
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "missed.txt"): tc.missed})
		for name, content := range tc.files {
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, name): content})
		}
		obs, err := JudgeM12(dir)
		if err != nil || len(obs) != tc.rows || obs[0].Kind != "x04-topology" || obs[1].Kind != "x04-order" || !first(obs[len(obs)-1], "x04-missed", tc.want) {
			t.Errorf("JudgeM12() with %s = %+v, %v; want %d rows with x04-missed %q", tc.name, obs, err, tc.rows, tc.want)
		}
	}
	// What the record shows of the block fails without every name too.
	regrant := record(ev{"p1", 10, "block-state", map[string]string{"block": "b-1", "to": "Cooling"}}, ev{"p1", 20, "block-state", map[string]string{"block": "b-1", "from": "Cooling", "to": "Prepared"}})
	early := record(ev{"p1", 10, "block-state", map[string]string{"block": "b-1", "to": "Cleaning"}}, ev{"p1", 20, "prepare-result", map[string]string{"claim": "c", "cdiID": "x"}},
		ev{"p1", 30, "block-state", map[string]string{"block": "b-1", "to": "Available"}})
	for _, tc := range []struct {
		handover, want string
		record         []events.Event
	}{
		{`{"block": "b-1", "old": "a", "oldEpoch": "e"}`, "fail b-1 went from Cooling to Prepared", regrant},
		{`{"block": "b-1", "new": "c", "old": "a"}`, "fail b-1 went from Cooling to Prepared", regrant},
		{`{"block": "b-1", "new": "c", "old": "a"}`, "fail Prepare of claim c succeeded at boottime 20", early},
	} {
		dir := writeRun(t, tc.record, callC)
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "handover.json"): tc.handover})
		if obs, err := JudgeM12(dir); err != nil || len(obs) != 2 || !first(obs[1], "x04-order", tc.want) || !strings.Contains(fmt.Sprint(obs[1].Reasons), "handover.json names no") {
			t.Errorf("JudgeM12() with %s = %+v, %v; want x04-order %q beside the missing name", tc.handover, obs, err, tc.want)
		}
	}
	// A missed.txt that cannot be read may name a miss.
	dir := writeRun(t, nil, callC)
	if err := os.Mkdir(filepath.Join(dir, "missed.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if obs, err := JudgeM12(dir); err != nil || len(obs) != 10 || !first(obs[9], "x04-missed", "void ") {
		t.Errorf("JudgeM12() with an unreadable missed.txt = %+v, %v; want x04-missed void", obs, err)
	}
}

func TestJudgeM12Replay(t *testing.T) {
	t.Parallel()
	refused := refusal(claimA, epochA)
	all := replies(refused, "offer", "answer", "delete")
	for _, tc := range []struct {
		name, replies, sent, refused string // no replies.jsonl if replies is empty
		exit                         string // of the replay, 0 if empty
	}{
		{"each refused", all, "holds", "holds", ""},
		{"no replies.jsonl", "", "void", "void", ""},
		{"no request", "\n", "void", "void", ""},
		{"no answer replayed", replies(refused, "offer", "delete"), "void", "holds", ""},
		{"no reply to the delete", replies(refused, "offer", "answer") + replies("", "delete"), "void", "void", ""},
		{"no reply to a second delete", all + replies("", "delete"), "holds", "void", ""},
		{"the delete accepted", replies(refused, "offer", "answer") + replies("d6:result2:oke", "delete"), "holds", "fail", ""},
		{"refused for another reason", all + replies("d6:result5:error12:error-reason15:Unknown call-ide", "delete"), "holds", "fail", ""},
		{"refused for another claim", all + replies(refusal("c", epochA), "delete"), "holds", "fail", ""},
		{"refused for another epoch", all + replies(refusal(claimA, "e"), "delete"), "holds", "fail", ""},
		{"cut in a later request", all + "{", "void", "void", ""},
		{"a bracket after the last request", all + "}", "void", "void", ""},
		{"the delete accepted, cut after it", all + replies("d6:result2:oke", "delete") + "{", "void", "fail", ""},
		{"a bad line, then the delete accepted", all + "x\n" + replies("d6:result2:oke", "delete"), "void", "fail", ""},
		{"a bad line before the last refusal", replies(refused, "offer", "answer") + "x\n" + replies(refused, "delete"), "void", "void", ""},
		{"the replay ended with 255", all, "void", "void", "255"},
		{"no exit status", all, "void", "void", "none"},
		{"the delete accepted, the replay ended with 255", all + replies("d6:result2:oke", "delete"), "void", "fail", "255"},
		{"accepted beside no reply", all + replies("", "delete") + replies("d6:result2:oke", "delete"), "holds", "fail", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, callC)
			path := filepath.Join(dir, "replies.jsonl")
			err := os.Remove(path)
			if err == nil && tc.replies != "" {
				err = os.WriteFile(path, []byte(tc.replies), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			switch path := filepath.Join(dir, "replay.exit"); tc.exit {
			case "":
			case "none":
				err = os.Remove(path)
			default:
				err = os.WriteFile(path, []byte(tc.exit+"\n"), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			sendReplay(t, dir, 1, 0, "10.77.0.11:16560")
			obs, err := JudgeM12(dir)
			if err != nil || len(obs) != 9 || obs[3].Kind != "m12-replay-sent" || string(obs[3].Result) != tc.sent ||
				obs[4].Kind != "m12-refused" || string(obs[4].Result) != tc.refused {
				t.Errorf("JudgeM12() = %+v, %v; want m12-replay-sent %s, m12-refused %s", obs, err, tc.sent, tc.refused)
			}
		})
	}
}

// sendReplay writes the bridge capture of the requests in dir's
// replies.jsonl, sent to gate sec seconds after the replay row began but
// for the first skip, with that row and the gates of blocks b-1 and b-2.
func sendReplay(t *testing.T, dir string, sec float64, skip int, gate string) {
	t.Helper()
	rs, _ := readReplays(filepath.Join(dir, "replies.jsonl"))
	var udps []capture.UDP
	for _, r := range rs[min(skip, len(rs)):] {
		u := udp(100+sec, "10.77.0.10:40000", gate)
		u.Payload = r.Sent
		udps = append(udps, u)
	}
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "steps.txt"): at(100).Format(time.RFC3339Nano) + " row replay\n",
		filepath.Join(dir, "capture", "bridge.pcap"): "",
		filepath.Join(dir, "endpointownerships.json"): `{"items": [{"spec": {"blocks": [{"name": "b-1", "gateIngress": {"bindIP": "10.77.0.11", "port": 16560}},
			{"name": "b-2", "gateIngress": {"bindIP": "10.77.0.11", "port": 16617}}]}}]}`})
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
}

// TestJudgeM12Gate has each request refused as A's block's gate would, but
// not shown to have gone there.
func TestJudgeM12Gate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, gate, lack, want string
		sec                    float64
		skip                   int
	}{
		{name: "at the gate", gate: "10.77.0.11:16560", want: "holds"},
		{name: "at the other block's gate", gate: "10.77.0.11:16617", want: "void the replay is not shown at b-1's gate"},
		{name: "one request at no gate", gate: "10.77.0.11:16560", skip: 1, want: "void the replay is not shown at b-1's gate: the bridge capture has no request 1"},
		{name: "before the replay row", gate: "10.77.0.11:16560", sec: -1, want: "void the replay is not shown at b-1's gate"},
		{name: "no bridge capture", gate: "10.77.0.11:16560", lack: "capture/bridge.pcap", want: "void the replay is not shown at b-1's gate"},
		{name: "no steps.txt", gate: "10.77.0.11:16560", lack: "steps.txt", want: "void the replay is not shown at b-1's gate"},
		{name: "no gates", gate: "10.77.0.11:16560", lack: "endpointownerships.json", want: "void the replay is not shown at b-1's gate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, callC)
			sendReplay(t, dir, tc.sec, tc.skip, tc.gate)
			if tc.lack != "" {
				if err := os.Remove(filepath.Join(dir, tc.lack)); err != nil {
					t.Fatal(err)
				}
			}
			if obs, err := JudgeM12(dir); err != nil || !first(obs[3], "m12-replay-sent", tc.want) {
				t.Errorf("JudgeM12() = %+v, %v; want m12-replay-sent %q", obs, err, tc.want)
			}
		})
	}
}

func TestJudgeM12Journal(t *testing.T) {
	t.Parallel()
	handedOver := record(
		ev{"p1", 10, "block-state", map[string]string{"block": "b-1", "to": "Cleaning"}},
		ev{"p1", 50, "block-state", map[string]string{"block": "b-1", "to": "Available"}},
		ev{"p1", 60, "prepare-result", map[string]string{"claim": "c", "cdiID": "dra.voip/endpoint=c"}},
		ev{"p1", 70, "authorize-result", map[string]string{"claim": "c", "result": "OK"}},
	)
	both := append(slices.Clone(callC), journal.Record{Kind: journal.Request, ID: "a1", CallID: "call-a", FromTag: "f"})
	for _, tc := range []struct {
		name, want string
		ng         []journal.Record
		damaged    bool // after the records
	}{
		{"call c only", "holds", callC, false},
		{"call a too", "fail", both, false},
		{"no call c", "void", []journal.Record{}, false},
		{"no journal", "void", nil, false},
		{"call c, damaged", "void", callC, true},
		{"call a too, damaged", "fail", both, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, handedOver, tc.ng)
			if tc.damaged {
				f, err := os.OpenFile(filepath.Join(dir, "journal-worker-a-c.ng.journal"), os.O_WRONLY, 0)
				if err == nil {
					_, err = f.WriteAt([]byte{1}, 1<<16-1)
					err = errors.Join(err, f.Close())
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			obs, err := JudgeM12(dir)
			if err != nil || len(obs) != 9 || obs[2].Kind != "m12-journal-clean" || string(obs[2].Result) != tc.want {
				t.Errorf("JudgeM12() = %+v, %v; want m12-journal-clean %s", obs, err, tc.want)
			}
		})
	}
}

// A topology or an order that is not X04's leaves what another row shows.
func TestVerdictBesideTopology(t *testing.T) {
	t.Parallel()
	early := record(ev{"p1", 10, "block-state", map[string]string{"block": "b-1", "to": "Cleaning"}},
		ev{"p1", 40, "prepare-result", map[string]string{"claim": "c", "cdiID": "dra.voip/endpoint=c"}},
		ev{"p1", 50, "block-state", map[string]string{"block": "b-1", "to": "Available"}},
		ev{"p1", 70, "authorize-result", map[string]string{"claim": "c", "result": "OK"}})
	oneBlock := `{"items": [` + slice("dra.voip", "worker-a", "10.77.0.11", 4) + `]}`
	judgeX04 := func(dir string) ([]g1.Observation, error) { return JudgeX04(dir, "main") }
	for _, tc := range []struct {
		name, want, reason string
		judge              func(string) ([]g1.Observation, error)
		record             []events.Event
		ng                 []journal.Record
		slices             string
	}{
		{"M12, nothing seen", "INVALID", "x04-topology", JudgeM12, nil, callC, oneBlock},
		{"M12, prepared early", "FAIL", "x04-order", JudgeM12, early, callC, oneBlock},
		{"M12, prepared early, no slices.json", "FAIL", "x04-order", JudgeM12, early, callC, ""},
		{"M12, another call in the journal", "FAIL", "m12-journal-clean", JudgeM12, nil, append(own("call-c"), own("call-a")...), oneBlock},
		{"X04, prepared early", "FAIL", "x04-order", judgeX04, early, callC, oneBlock},
		{"X04, prepared early, no slices.json", "FAIL", "x04-order", judgeX04, early, callC, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, tc.record, tc.ng)
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "slices.json"): tc.slices, filepath.Join(dir, "steps.txt"): stepsLog(rows(0, 20)...)})
			if tc.slices == "" {
				if err := os.Remove(filepath.Join(dir, "slices.json")); err != nil {
					t.Fatal(err)
				}
			}
			obs, err := tc.judge(dir)
			r := g1.VariantRun{Observations: obs}
			r.Judge()
			if err != nil || string(r.Verdict.Value) != tc.want || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), tc.reason) {
				t.Errorf("verdict %+v, %v; want %s for %s", r.Verdict, err, tc.want, tc.reason)
			}
		})
	}
}
