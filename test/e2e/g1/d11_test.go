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

package g1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

const (
	d11Spec     = "/var/run/cdi/dra.voip-claim-c1.json"
	d11Endpoint = "/var/lib/dra-voip/claims/c1/endpoint.json"
)

// stamp puts the events of r in the boot "new", 10 ns apart from ns.
func stamp(r []events.Event, ns int64) []events.Event {
	for i := range r {
		r[i].BootID, r[i].Boottime = "new", ns+int64(10*i)
	}
	return r
}

// rebuildRecord is dra-voip-node's record of a boot that writes the spec
// back and keeps endpoint.json, then registers.
func rebuildRecord() []events.Event {
	return stamp(record(
		"self-check", `{}`,
		"rename", `{"path":"`+d11Spec+`"}`,
		"dir-fsync", `{"dir":"/var/run/cdi"}`,
		"read-back", `{"path":"`+d11Spec+`","sha256":"s1"}`,
		"dir-fsync", `{"dir":"/var/lib/dra-voip/claims/c1"}`,
		"read-back", `{"path":"`+d11Endpoint+`","sha256":"e1"}`,
		"register", `{"node":"worker-a"}`,
	), 1000)
}

// started is kubelet's journal line for a start of dra-voip-node's
// container at second s past 15:33.
func started(s int) string {
	return fmt.Sprintf(`2026-12-10T15:33:%02d.261858+00:00 worker-a kubelet[860]: I1210 15:33:%02d.261736     860 event.go:395] "Event occurred" `+
		`object="dra-voip-system/dra-voip-node-d896d" fieldPath="spec.containers{node}" kind="Pod" apiVersion="v1" type="Normal" reason="Started" message="Container started"`+"\n", s, s)
}

// observerRecord is the observer's record of the same boot.
func observerRecord() []events.Event {
	return stamp(record(
		"start", `{"pid":300}`,
		"watch", `{"dir":"/var/run/cdi"}`,
		"watch", `{"dir":"/var/lib/kubelet/plugins_registry"}`,
		"ready", `{}`,
		"inotify", `{"dir":"/var/run/cdi","name":"dra.voip-claim-c1.json.x.tmp","mask":["IN_CREATE"]}`,
		"inotify", `{"dir":"/var/run/cdi","name":"dra.voip-claim-c1.json","mask":["IN_MOVED_TO"]}`,
		"inotify", `{"dir":"/var/lib/kubelet/plugins_registry","name":"dra.voip-reg.sock","mask":["IN_DELETE"]}`,
		"inotify", `{"dir":"/var/lib/kubelet/plugins_registry","name":"dra.voip-reg.sock","mask":["IN_CREATE"]}`,
	), 10)
}

func d11Reset() Reset {
	cdi := "dra.voip/endpoint=claim-c1"
	return Reset{UID: "c1", Files: map[string]string{d11Spec: "s1", d11Endpoint: "e1"}, Boots: [2]string{"old", "new"},
		NodeBoots: [2]string{"old", "new"}, Checkpoint: [2]string{cdi, cdi},
		Claims: [2]map[string]string{{"c1": "ep-1", "c2": "ep-2"}, {"c1": "ep-1", "c2": "ep-2"}},
		Node:   rebuildRecord(), Observer: observerRecord(), Journal: started(51), Container: "e1"}
}

// restarted gives r's record to process "p1" and adds the same record of
// a second process "p2" in the boot, numbered from 1 again, its
// container's start, and the observer's lines of its spec and socket.
func restarted(r *Reset) {
	again := rebuildRecord()
	for i := range r.Node {
		r.Node[i].Process, again[i].Process = "p1", "p2"
		again[i].Boottime += 1000
	}
	r.Node = append(r.Node, again...)
	r.Journal += started(53)
	seen := stamp(slices.Clone(r.Observer[4:8]), 2000)
	for i := range seen {
		seen[i].Seq = uint64(len(r.Observer) + i + 1)
	}
	r.Observer = append(r.Observer, seen...)
}

// rebuiltAgain has r's process end as its rebuild fails, and a second one
// rebuild and register.
func rebuiltAgain(r *Reset) {
	restarted(r)
	second := slices.Clone(r.Node[7:])
	r.Node = r.Node[:7]
	stops(r, rebuildError)
	r.Node = append(r.Node, second...)
}

// rebuildError is the error of a rebuild that could not write c1's spec.
const rebuildError = "claim c1 of block ep-1: write /var/run/cdi/dra.voip-claim-c1.json: input/output error"

// stops has r's process end at 15:33:52 with err before it registers, and
// kubelet's journal go on to 15:33:54.
func stops(r *Reset, err string) {
	last := len(r.Node) - 1
	r.Node[last].Kind, r.Node[last].Data = "stop", json.RawMessage(`{"error":"`+err+`"}`)
	r.Node[last].Realtime = time.Date(2026, 12, 10, 15, 33, 52, 0, time.UTC).UnixNano()
	r.Observer = r.Observer[:6]
	r.Journal += strings.ReplaceAll(started(54), "{node}", "{kube-proxy}")
}

// registerFirst swaps the spec's rename and the register event of r.
func registerFirst(r *Reset) {
	r.Node[1], r.Node[6] = r.Node[6], r.Node[1]
	r.Node[1].Seq, r.Node[6].Seq = 2, 7
}

// unwritten takes the spec's write from dra-voip-node's record of r, or
// only the observer's sight of it.
func unwritten(r *Reset, node bool) {
	if node {
		r.Node = slices.Delete(r.Node, 1, 4)
	}
	r.Observer = slices.Delete(r.Observer, 4, 6)
	for _, record := range [][]events.Event{r.Node, r.Observer} {
		for i := range record {
			record[i].Seq = uint64(i + 1)
		}
	}
}

func TestRebuildBeforeRegister(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Reset)
		want   runjson.JudgmentResult
	}{
		{"spec renamed, endpoint.json kept", func(*Reset) {}, "holds"},
		{"both renamed", func(r *Reset) {
			r.Node = slices.Insert(r.Node, 4, events.Event{BootID: "new", Kind: "rename", Data: []byte(`{"path":"` + d11Endpoint + `"}`)})
			for i := range r.Node {
				r.Node[i].Seq = uint64(i + 1)
			}
		}, "holds"},
		{"register before the spec's rename", registerFirst, "fail"},
		{"no directory sync of the kept file", func(r *Reset) { r.Node[4].Data = []byte(`{"dir":"/var/lib/dra-voip/claims"}`) }, "fail"},
		{"the spec renamed after its sync", func(r *Reset) {
			r.Node[1], r.Node[2] = r.Node[2], r.Node[1]
			r.Node[1].Seq, r.Node[2].Seq = 2, 3
		}, "fail"},
		{"a gap", func(r *Reset) { r.Node = slices.Delete(r.Node, 2, 3) }, "void"},
		{"the head lost", func(r *Reset) { r.Node = r.Node[1:] }, "void"},
		{"the tail lost", func(r *Reset) { r.Node = r.Node[:6] }, "void"},
		{"events of the old boot only", func(r *Reset) { r.Boots[1] = "newer" }, "void"},
		{"one file hashed", func(r *Reset) { delete(r.Files, d11Endpoint) }, "void"},
		{"the socket made before the spec", func(r *Reset) { r.Observer[5].Data, r.Observer[7].Data = r.Observer[7].Data, r.Observer[5].Data }, "fail"},
		{"the spec never written back", func(r *Reset) { unwritten(r, true) }, "fail"},
		{"the spec written back, the observer did not see it", func(r *Reset) { unwritten(r, false) }, "void"},
		{"the spec's write lost in a gap, the observer did not see it", func(r *Reset) {
			unwritten(r, false)
			r.Node = slices.Delete(r.Node, 1, 4)
		}, "void"},
		{"the spec kept and read back", func(r *Reset) {
			unwritten(r, false)
			r.Node[1].Data = []byte(`{"path":"other"}`)
		}, "void"},
		{"the spec kept, registered before the read-back", func(r *Reset) {
			unwritten(r, false)
			r.Node[1].Data = []byte(`{"path":"other"}`)
			r.Node[3], r.Node[6] = r.Node[6], r.Node[3]
			r.Node[3].Seq, r.Node[6].Seq = 4, 7
		}, "fail"},
		{"the spec written back only by the second process, unseen", func(r *Reset) {
			restarted(r)
			for _, i := range []int{1, 3} {
				r.Node[i].Data = []byte(`{"path":"other"}`)
			}
			for i := range r.Observer {
				if r.Observer[i].Kind == "inotify" {
					r.Observer[i].Data = bytes.ReplaceAll(r.Observer[i].Data, []byte("claim-c1"), []byte("claim-x"))
				}
			}
		}, "fail"},
		{"only another claim's spec written back", func(r *Reset) {
			unwritten(r, false)
			for i := range r.Node[1:4] {
				r.Node[i+1].Data = []byte(`{"path":"/var/run/cdi/dra.voip-claim-x.json"}`)
			}
		}, "fail"},
		{"the spec only differs, its hash before the reset not read", func(r *Reset) {
			unwritten(r, false)
			r.Node[1].Kind, r.Node[3].Kind = "differs", "differs"
			delete(r.Files, d11Spec)
		}, "fail"},
		{"the spec only differs, its hash before the reset not read, a start the log lacks", func(r *Reset) {
			unwritten(r, false)
			r.Node[1].Kind, r.Node[3].Kind = "differs", "differs"
			delete(r.Files, d11Spec)
			r.Journal += started(53)
		}, "void"},
		{"the CDI directory on tmpfs", func(r *Reset) { r.CDIFS = "tmpfs" }, "holds"},
		{"the CDI directory on a disk", func(r *Reset) { r.CDIFS = "ext2/ext3" }, "void"},
		{"the CDI directory on a disk, register first", func(r *Reset) { r.CDIFS = "ext2/ext3"; registerFirst(r) }, "fail"},
		{"the observer ready late", func(r *Reset) { r.Observer = stamp(r.Observer, 1000) }, "void"},
		{"no ready line", func(r *Reset) { r.Observer[3].Kind = "watch" }, "void"},
		{"an overflow", func(r *Reset) { r.Observer[4].Data = []byte(`{"mask":["IN_Q_OVERFLOW"]}`) }, "void"},
		{"a lost watch", func(r *Reset) {
			r.Observer[6].Data = []byte(`{"dir":"/var/lib/kubelet/plugins_registry","mask":["IN_IGNORED"]}`)
		}, "void"},
		{"the observer restarted", func(r *Reset) { r.Observer = append(r.Observer, stamp(record("start", `{"pid":301}`), 90)...) }, "void"},
		{"an observer line missing", func(r *Reset) { r.Observer = slices.Delete(r.Observer, 4, 5) }, "void"},
		{"no socket seen", func(r *Reset) { r.Observer = r.Observer[:7] }, "void"},
		{"another container started", func(r *Reset) { r.Journal += strings.ReplaceAll(started(52), "{node}", "{kube-proxy}") }, "holds"},
		{"a start whose process the log lacks", func(r *Reset) { r.Journal += started(53) }, "void"},
		{"no journal", func(r *Reset) { r.Journal = "" }, "void"},
		{"a process without a start", func(r *Reset) { restarted(r); r.Journal = started(51) }, "void"},
		{"register first, a start the log lacks", func(r *Reset) { registerFirst(r); r.Journal += started(53) }, "fail"},
		{"dra-voip-node restarted in the boot", restarted, "holds"},
		{"restarted, then register first", func(r *Reset) {
			restarted(r)
			r.Node[8], r.Node[13] = r.Node[13], r.Node[8]
			r.Node[8].Seq, r.Node[13].Seq = 2, 7
		}, "fail"},
		{"restarted, one socket seen", func(r *Reset) { restarted(r); r.Observer = r.Observer[:11] }, "void"},
		{"restarted, the spec removed before the second socket", func(r *Reset) {
			restarted(r)
			r.Observer[9].Data = []byte(`{"dir":"/var/run/cdi","name":"dra.voip-claim-c1.json","mask":["IN_DELETE"]}`)
		}, "fail"},
		{"restarted, a gap in the second process", func(r *Reset) { restarted(r); r.Node = slices.Delete(r.Node, 9, 10) }, "void"},
		{"restarted, the head of the first record lost, the observer ready after it", func(r *Reset) {
			restarted(r)
			r.Node = r.Node[2:]
			r.Observer[3].Boottime = 1015
			r.Observer = slices.Delete(r.Observer, 4, 6)
			for i := range r.Observer {
				r.Observer[i].Seq = uint64(i + 1)
			}
		}, "void"},
		{"restarted before registering", func(r *Reset) { restarted(r); r.Node = slices.Delete(r.Node, 6, 7) }, "void"},
		{"the rebuild failed, no register", func(r *Reset) { stops(r, rebuildError) }, "fail"},
		{"the rebuild failed, a start after the stop", func(r *Reset) {
			stops(r, rebuildError)
			r.Journal += started(53)
		}, "void"},
		{"the rebuild failed, the journal ends before the stop", func(r *Reset) { stops(r, rebuildError); r.Journal = started(51) }, "void"},
		{"the rebuild failed, no journal", func(r *Reset) { stops(r, rebuildError); r.Journal = "" }, "void"},
		{"the rebuild failed, an event lost", func(r *Reset) {
			stops(r, rebuildError)
			r.Node = slices.Delete(r.Node, 3, 4)
		}, "void"},
		{"the rebuild failed, then rebuilt by a second process", rebuiltAgain, "void"},
		{"the rebuild failed, a second process whose start the journal lacks", func(r *Reset) {
			rebuiltAgain(r)
			r.Journal = strings.Replace(r.Journal, started(53), "", 1)
		}, "void"},
		{"a stop for another reason", func(r *Reset) { stops(r, "list nodes: connection refused") }, "void"},
		{"a stop for another claim's rebuild", func(r *Reset) { stops(r, strings.ReplaceAll(rebuildError, "c1", "c2")) }, "void"},
		{"register first, then a gap", func(r *Reset) { registerFirst(r); r.Node = slices.Delete(r.Node, 3, 4) }, "fail"},
		{"a gap before register first", func(r *Reset) { registerFirst(r); r.Node = r.Node[1:] }, "void"},
		{"register first, then a process without a register event", func(r *Reset) {
			restarted(r)
			r.Node[1], r.Node[6] = r.Node[6], r.Node[1]
			r.Node[1].Seq, r.Node[6].Seq = 2, 7
			r.Node = r.Node[:13]
		}, "fail"},
		{"register first, then a gap in the second process", func(r *Reset) {
			restarted(r)
			registerFirst(r)
			r.Node = slices.Delete(r.Node, 9, 10)
		}, "fail"},
		{"a gap after registering", func(r *Reset) {
			r.Node = append(r.Node, stamp(record("prepare", `{}`), 2000)...)
			r.Node[7].Seq = 9
		}, "void"},
		{"register first, the observer ready late", func(r *Reset) { registerFirst(r); r.Observer = stamp(r.Observer, 1000) }, "fail"},
		{"register first, an overflow", func(r *Reset) {
			registerFirst(r)
			r.Observer[4].Data = []byte(`{"mask":["IN_Q_OVERFLOW"]}`)
		}, "fail"},
		{"register first, an overflow, an event of the record lost", func(r *Reset) {
			registerFirst(r)
			r.Observer[4].Data = []byte(`{"mask":["IN_Q_OVERFLOW"]}`)
			r.Node = slices.Delete(r.Node, 3, 4)
		}, "fail"},
		{"the socket first after an overflow", func(r *Reset) {
			r.Observer[4].Data = []byte(`{"mask":["IN_Q_OVERFLOW"]}`)
			r.Observer[5].Data, r.Observer[7].Data = r.Observer[7].Data, r.Observer[5].Data
		}, "void"},
		{"register first, the observer restarted", func(r *Reset) {
			registerFirst(r)
			r.Observer = append(r.Observer, stamp(record("start", `{"pid":301}`), 90)...)
		}, "fail"},
	} {
		r := d11Reset()
		tc.change(&r)
		if o := RebuildBeforeRegister(r); o.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestBootChanged(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Reset)
		want   runjson.JudgmentResult
	}{
		{"a reboot", func(*Reset) {}, "holds"},
		{"the same boot", func(r *Reset) { r.Boots[1] = "old" }, "void"},
		{"the Node's boot ID unchanged", func(r *Reset) { r.NodeBoots[1] = "old" }, "void"},
		{"not measured", func(r *Reset) { r.NodeBoots = [2]string{} }, "void"},
		{"the Node's boot ID after not read", func(r *Reset) { r.NodeBoots[1] = "" }, "void"},
	} {
		r := d11Reset()
		tc.change(&r)
		if o := BootChanged(r); o.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestBootQuarantined(t *testing.T) {
	q := func(block, reason string) v1alpha1.BlockQuarantine {
		return v1alpha1.BlockQuarantine{Spec: v1alpha1.BlockQuarantineSpec{Block: block, Reason: reason}}
	}
	for _, tc := range []struct {
		name  string
		block string
		qs    []v1alpha1.BlockQuarantine
		want  runjson.JudgmentResult
	}{
		{"BootChange", "b0", []v1alpha1.BlockQuarantine{q("b1", "UnplannedEnd"), q("b0", "BootChange")}, "holds"},
		{"another reason", "b0", []v1alpha1.BlockQuarantine{q("b0", "UnplannedEnd")}, "fail"},
		{"another block", "b0", []v1alpha1.BlockQuarantine{q("b1", "BootChange")}, "fail"},
		{"none", "b0", []v1alpha1.BlockQuarantine{}, "fail"},
		{"not read", "b0", nil, "void"},
		{"no block", "", []v1alpha1.BlockQuarantine{q("", "BootChange")}, "void"},
	} {
		if o := BootQuarantined(tc.block, tc.qs); o.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestRelayNotRestarted(t *testing.T) {
	for _, tc := range []struct {
		before, after, end int
		want               runjson.JudgmentResult
	}{
		{1, 0, 0, "holds"},
		{1, 1, 1, "fail"},
		{1, 0, 1, "fail"},
		// Its Pod, and the container with it, was removed meanwhile.
		{1, 1, 0, "fail"},
		{1, 1, -1, "fail"},
		{1, 0, -1, "void"},
		{1, -1, 0, "void"},
		{0, 0, 0, "void"},
		{-1, 0, 0, "void"},
		{0, 0, 1, "fail"},
	} {
		if o := RelayNotRestarted(tc.before, tc.after, tc.end); o.Result != tc.want {
			t.Errorf("%d, %d, then %d containers: %s %q, want %s", tc.before, tc.after, tc.end, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestCallCarried(t *testing.T) {
	for _, tc := range []struct {
		name        string
		running     bool
		first, last int64
		want        runjson.JudgmentResult
	}{
		{"carried", true, 100, 150, "holds"},
		{"ended", false, 100, 150, "void"},
		{"no packets", true, 100, 100, "void"},
		{"first not read", true, -1, 150, "void"},
		{"last not read", true, 100, -1, "void"},
	} {
		if o := CallCarried(tc.running, tc.first, tc.last); o.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestSameCDI(t *testing.T) {
	again := stamp(record("prepare-result", `{"claim":"c1","cdiID":"dra.voip/endpoint=claim-c1"}`), 2000)
	again[0].Seq = 8
	for _, tc := range []struct {
		name     string
		prepared bool
		change   func(*Reset)
		want     runjson.JudgmentResult
	}{
		{"starting", false, func(*Reset) {}, "holds"},
		{"prepared", true, func(r *Reset) { r.Node = append(r.Node, again...) }, "holds"},
		{"prepared, not prepared again", true, func(*Reset) {}, "void"},
		{"prepared again with an error", true, func(r *Reset) {
			r.Node = append(r.Node, again...)
			r.Node[7].Data = []byte(`{"claim":"c1","error":"BlockNotAvailable: block ep-1 is Quarantined"}`)
		}, "fail"},
		{"the container read other bytes", true, func(r *Reset) { r.Node, r.Container = append(r.Node, again...), "e2" }, "fail"},
		{"the container not read", true, func(r *Reset) { r.Node, r.Container = append(r.Node, again...), "" }, "void"},
		{"endpoint.json not read before the reset", true, func(r *Reset) {
			r.Node = append(r.Node, again...)
			delete(r.Files, d11Endpoint)
		}, "void"},
		{"a container before the reset", true, func(r *Reset) { r.Node, r.Containers = append(r.Node, again...), 1 }, "void"},
		{"a container before the reset that read other bytes", true, func(r *Reset) {
			r.Node, r.Containers, r.Container = append(r.Node, again...), 1, "e2"
		}, "void"},
		{"the containers before the reset not counted", true, func(r *Reset) { r.Node, r.Containers = append(r.Node, again...), -1 }, "void"},
		{"the containers not counted, refused as Quarantined", true, func(r *Reset) {
			r.Node, r.Containers = append(r.Node, again...), -1
			r.Node[7].Data = []byte(`{"claim":"c1","error":"claim c1: block ep-1 is Quarantined"}`)
		}, "void"},
		{"the containers not counted, refused as revoked", true, func(r *Reset) {
			r.Node, r.Containers = append(r.Node, again...), -1
			r.Node[7].Data = []byte(`{"claim":"c1","error":"ClaimRevoked: claim c1 was unprepared"}`)
		}, "fail"},
		{"the containers not counted, another CDI ID", true, func(r *Reset) {
			r.Node, r.Containers = append(r.Node, again...), -1
			r.Node[7].Data = []byte(`{"claim":"c1","cdiID":"dra.voip/endpoint=claim-c0"}`)
		}, "fail"},
		{"another spec read back", false, func(r *Reset) { r.Files[d11Spec] = "s0" }, "fail"},
		{"no read-back", false, func(r *Reset) { r.Node = r.Node[:3] }, "void"},
		{"not in the checkpoint before", false, func(r *Reset) { r.Checkpoint[0] = "" }, "void"},
		{"gone from the checkpoint after", false, func(r *Reset) { r.Checkpoint[1] = "" }, "fail"},
		{"the checkpoint after not read", false, func(r *Reset) { r.Checkpoint[1], r.Unread[1] = "", true }, "void"},
		{"no hashes before", false, func(r *Reset) { r.Files = nil }, "void"},
		{"in neither checkpoint", false, func(r *Reset) { r.Checkpoint = [2]string{} }, "void"},
		{"no checkpoint read", false, func(r *Reset) { r.Checkpoint, r.Unread = [2]string{}, [2]bool{true, true} }, "void"},
		{"the checkpoint before not read, not in the one after", false, func(r *Reset) {
			r.Checkpoint, r.Unread[0] = [2]string{}, true
		}, "void"},
		{"the checkpoint before not read, another spec read back", false, func(r *Reset) {
			r.Checkpoint[0], r.Unread[0], r.Files[d11Spec] = "", true, "s0"
		}, "fail"},
		{"the containers not counted, the container read other bytes", true, func(r *Reset) {
			r.Node, r.Containers, r.Container = append(r.Node, again...), -1, "e2"
		}, "fail"},
	} {
		r := d11Reset()
		tc.change(&r)
		if o := SameCDI(r, tc.prepared); o.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestNoNewAllocation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Reset)
		want   runjson.JudgmentResult
	}{
		{"the same claims", func(*Reset) {}, "holds"},
		{"a new claim", func(r *Reset) { r.Claims[1]["c3"] = "ep-3" }, "fail"},
		{"another device", func(r *Reset) { r.Claims[1]["c2"] = "ep-3" }, "fail"},
		{"not listed before", func(r *Reset) { r.Claims[0] = nil }, "void"},
		{"not listed after", func(r *Reset) { r.Claims[1] = nil }, "void"},
		{"none left after", func(r *Reset) { r.Claims[1] = map[string]string{} }, "holds"},
	} {
		r := d11Reset()
		tc.change(&r)
		if o := NoNewAllocation(r); o.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func d11Replay() Replay {
	return Replay{UID: "r1", Revoked: true, Reply: []byte(`{"claims":{"r1":{"error":"ClaimRevoked: claim r1 was unprepared"}}}`), Checked: true}
}

func TestRevokedReplayRejected(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Replay)
		want   runjson.JudgmentResult
	}{
		{"refused as revoked", func(*Replay) {}, "holds"},
		{"prepared", func(r *Replay) {
			r.Reply = []byte(`{"claims":{"r1":{"devices":[{"cdi_device_ids":["dra.voip/endpoint=claim-r1"]}]}}}`)
		}, "fail"},
		{"another reason", func(r *Replay) { r.Reply = []byte(`{"claims":{"r1":{"error":"BlockHeld: no"}}}`) }, "fail"},
		{"a spec left", func(r *Replay) { r.Spec = true }, "fail"},
		{"no reply", func(r *Replay) { r.Reply = nil }, "void"},
		{"not revoked before the reset", func(r *Replay) { r.Revoked = false }, "void"},
		{"not revoked before the reset, then prepared", func(r *Replay) {
			r.Revoked, r.Reply = false, []byte(`{"claims":{"r1":{"devices":[{"cdi_device_ids":["dra.voip/endpoint=claim-r1"]}]}}}`)
		}, "void"},
		{"not checked for what is left", func(r *Replay) { r.Checked = false }, "void"},
		{"a spec left, state.db not read", func(r *Replay) { r.Spec, r.Checked = true, false }, "fail"},
	} {
		r := d11Replay()
		tc.change(&r)
		if o := RevokedReplayRejected(r); o.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func d11Forcing() Forcing {
	return Forcing{Block: "ep-1", State: "Quarantined", UID: "n1", Written: "ep-1", Stored: true, Checked: true,
		Results: []string{"error: retry: BlockHeld: block ep-1 is held by claim c1", "error: BlockNotAvailable: block ep-1 is Quarantined"}}
}

func TestQuarantinedRejected(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Forcing)
		want   runjson.JudgmentResult
	}{
		{"held and not available", func(*Forcing) {}, "holds"},
		{"prepared", func(f *Forcing) { f.Results = append(f.Results, "dra.voip/endpoint=claim-n1") }, "fail"},
		{"another reason", func(f *Forcing) { f.Results = []string{"error: ClaimRevoked: no"} }, "fail"},
		{"not quarantined", func(f *Forcing) { f.State = "Starting" }, "fail"},
		{"a holder left", func(f *Forcing) { f.Holder = true }, "fail"},
		{"no Prepare", func(f *Forcing) { f.Results = nil }, "void"},
		{"another device", func(f *Forcing) { f.Written = "ep-2" }, "void"},
		{"state.db not read", func(f *Forcing) { f.State, f.Stored, f.Checked = "", false, false }, "void"},
		{"a spec left, state.db not read", func(f *Forcing) { f.State, f.Spec, f.Stored, f.Checked = "", true, false, false }, "fail"},
		{"not quarantined, the files not checked", func(f *Forcing) { f.State, f.Checked = "Starting", false }, "fail"},
		{"not in state.db, the files not checked", func(f *Forcing) { f.State, f.Checked = "", false }, "fail"},
	} {
		f := d11Forcing()
		tc.change(&f)
		if o := QuarantinedRejected(f); o.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestJudgeD11SpecNotWritten(t *testing.T) {
	for _, tc := range []struct{ boot, want string }{{"new", "FAIL"}, {"old", "INVALID"}} {
		r := d11Reset()
		unwritten(&r, true)
		r.NodeBoots[1] = tc.boot
		v := VariantRun{Observations: []Observation{RebuildBeforeRegister(r), BootChanged(r)}}
		v.JudgeD11()
		if string(v.Verdict.Value) != tc.want {
			t.Errorf("the spec never written back, the Node's boot ID %q: %s %q, want %s", tc.boot, v.Verdict.Value, v.Verdict.Reasons, tc.want)
		}
	}
}

func TestJudgeD11(t *testing.T) {
	newClaim := func(r *Reset) { r.Claims[1]["c3"] = "ep-3" }
	for _, tc := range []struct {
		name     string
		prepared bool
		change   func(*Reset, *Replay, *Forcing)
		want     runjson.VerdictValue
	}{
		{"all hold", false, func(*Reset, *Replay, *Forcing) {}, "PASS"},
		{"a new claim", false, func(r *Reset, _ *Replay, _ *Forcing) { newClaim(r) }, "FAIL"},
		{"the replay void and a new claim", false, func(r *Reset, p *Replay, _ *Forcing) { newClaim(r); p.Reply = nil }, "FAIL"},
		{"the same boot in /proc, register first", false, func(r *Reset, _ *Replay, _ *Forcing) {
			r.Boots[0] = "new"
			registerFirst(r)
		}, "INVALID"},
		{"the Node's boot ID unchanged, a new claim", false, func(r *Reset, _ *Replay, _ *Forcing) { r.NodeBoots[1] = "old"; newClaim(r) }, "INVALID"},
		{"not in the checkpoint before, a new claim", false, func(r *Reset, _ *Replay, _ *Forcing) { r.Checkpoint[0] = ""; newClaim(r) }, "INVALID"},
		{"a container before the reset, a new claim", true, func(r *Reset, _ *Replay, _ *Forcing) { r.Containers = 1; newClaim(r) }, "INVALID"},
		{"not revoked before the reset, a new claim", false, func(r *Reset, p *Replay, _ *Forcing) { p.Revoked = false; newClaim(r) }, "INVALID"},
		{"C6 given another device, a new claim", false, func(r *Reset, _ *Replay, f *Forcing) { f.Written = "ep-2"; newClaim(r) }, "INVALID"},
		{"the observer lost a watch, a new claim", false, func(r *Reset, _ *Replay, _ *Forcing) {
			r.Observer[6].Data = []byte(`{"mask":["IN_IGNORED"]}`)
			newClaim(r)
		}, "FAIL"},
		{"no file read before the reset", true, func(r *Reset, _ *Replay, _ *Forcing) { r.Files = nil }, "INVALID"},
		{"only the spec read before the reset", true, func(r *Reset, _ *Replay, _ *Forcing) { delete(r.Files, d11Endpoint) }, "INVALID"},
		{"an event of the record lost, a new claim", false, func(r *Reset, _ *Replay, _ *Forcing) { r.Node[2].Seq = 9; newClaim(r) }, "FAIL"},
		{"an event of the record lost", false, func(r *Reset, _ *Replay, _ *Forcing) { r.Node[2].Seq = 9 }, "INVALID"},
		{"the observer lost a watch, register first", false, func(r *Reset, _ *Replay, _ *Forcing) {
			r.Observer[6].Data = []byte(`{"mask":["IN_IGNORED"]}`)
			registerFirst(r)
		}, "FAIL"},
		{"a start the log lacks, register first", false, func(r *Reset, _ *Replay, _ *Forcing) { r.Journal += started(53); registerFirst(r) }, "FAIL"},
		{"the CDI directory on a disk", false, func(r *Reset, _ *Replay, _ *Forcing) { r.CDIFS = "ext2/ext3" }, "INVALID"},
		{"the CDI directory on a disk, register first", false, func(r *Reset, _ *Replay, _ *Forcing) { r.CDIFS = "ext2/ext3"; registerFirst(r) }, "FAIL"},
		{"a boot ID not read, a new claim", false, func(r *Reset, _ *Replay, _ *Forcing) { r.NodeBoots[1] = ""; newClaim(r) }, "FAIL"},
		{"no checkpoint before, a new claim", false, func(r *Reset, _ *Replay, _ *Forcing) {
			r.Checkpoint[0], r.Unread[0] = "", true
			newClaim(r)
		}, "FAIL"},
		{"the containers not counted, a new claim", true, func(r *Reset, _ *Replay, _ *Forcing) { r.Containers = -1; newClaim(r) }, "FAIL"},
		{"no UID of relay-1's claim and no checkpoint before", false, func(r *Reset, _ *Replay, _ *Forcing) {
			r.UID, r.Files, r.Checkpoint[0], r.Unread[0] = "", nil, "", true
		}, "INVALID"},
		{"no UID of relay-1's claim, a new claim", false, func(r *Reset, _ *Replay, _ *Forcing) {
			r.UID, r.Files, r.Checkpoint = "", nil, [2]string{}
			newClaim(r)
		}, "FAIL"},
		{"no state.db before, a new claim", false, func(r *Reset, p *Replay, _ *Forcing) { p.Revoked, p.Unread = false, true; newClaim(r) }, "FAIL"},
		{"no C6 claim, a new claim", false, func(r *Reset, _ *Replay, f *Forcing) { f.UID, f.Written = "", ""; newClaim(r) }, "FAIL"},
		{"no C6 claim", false, func(_ *Reset, _ *Replay, f *Forcing) { f.UID, f.Written = "", "" }, "INVALID"},
		{"the observer lost a watch", false, func(r *Reset, _ *Replay, _ *Forcing) { r.Observer[6].Data = []byte(`{"mask":["IN_IGNORED"]}`) }, "INVALID"},
	} {
		r, p, f := d11Reset(), d11Replay(), d11Forcing()
		again := stamp(record("prepare-result", `{"claim":"c1","cdiID":"dra.voip/endpoint=claim-c1"}`), 2000)
		again[0].Seq = 8
		r.Node = append(r.Node, again...)
		tc.change(&r, &p, &f)
		v := VariantRun{Observations: []Observation{RebuildBeforeRegister(r), SameCDI(r, tc.prepared), NoNewAllocation(r), BootChanged(r),
			RevokedReplayRejected(p), QuarantinedRejected(f)}}
		v.JudgeD11()
		if v.Verdict.Value != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, v.Verdict.Value, v.Verdict.Reasons, tc.want)
		}
	}
}

// TestJudgeD11EachVoid voids each observation in turn: the run is INVALID,
// never PASS, and FAIL when any other one fails.
func TestJudgeD11EachVoid(t *testing.T) {
	kinds := []string{"d11-rebuild-before-register", "d11-same-cdi", "d11-no-new-allocation", "d11-boot-id-changed",
		"d11-revoked-replay-rejected", "d11-quarantined-new-uid-rejected"}
	for _, void := range kinds {
		for _, fail := range append(kinds, "") {
			if fail == void {
				continue
			}
			var r VariantRun
			for _, kind := range kinds {
				c := check{kind: kind}
				switch kind {
				case void:
					c.voidf("observation-requirement", "not read")
				case fail:
					c.fail("a violation")
				}
				r.Observations = append(r.Observations, c.done())
			}
			want := runjson.VerdictValue("FAIL")
			if fail == "" {
				want = "INVALID"
			}
			if r.JudgeD11(); r.Verdict.Value != want {
				t.Errorf("%s void, %q fails: %s, want %s", void, fail, r.Verdict.Value, want)
			}
			if r.JudgeRegisterEarly(true); r.Verdict.Value != "INVALID" {
				t.Errorf("register-early, %s void, %q fails: %s, want INVALID", void, fail, r.Verdict.Value)
			}
		}
	}
}

// earlyReset is a register-early run whose evidence is whole.
func earlyReset() Reset {
	r := d11Reset()
	registerFirst(&r)
	again := stamp(record("prepare-result", `{"claim":"c1","cdiID":"dra.voip/endpoint=claim-c1"}`), 2000)
	again[0].Seq = 8
	r.Node = append(r.Node, again...)
	return r
}

func TestJudgeRegisterEarly(t *testing.T) {
	early, unwrote := earlyReset(), d11Reset()
	unwritten(&unwrote, true)
	for _, tc := range []struct {
		name string
		r    Reset
		hit  bool
		want runjson.VerdictValue
	}{
		{"registered early", early, true, "PASS"},
		{"the point not hit", early, false, "INVALID"},
		{"the order not seen", d11Reset(), true, "INVALID"},
		{"the spec never written back", unwrote, true, "INVALID"},
		{"no reboot", func() Reset { r := early; r.NodeBoots[1] = "old"; return r }(), true, "INVALID"},
		{"a container before the reset", func() Reset { r := early; r.Containers = 2; return r }(), true, "INVALID"},
		{"a boot ID not read", func() Reset { r := early; r.Boots[0] = ""; return r }(), true, "INVALID"},
		{"the containers not counted", func() Reset { r := early; r.Containers = -1; return r }(), true, "INVALID"},
		{"the observer lost a watch", func() Reset {
			r := early
			r.Observer = slices.Clone(r.Observer)
			r.Observer[6].Data = []byte(`{"mask":["IN_IGNORED"]}`)
			return r
		}(), true, "INVALID"},
	} {
		v := VariantRun{Observations: []Observation{RebuildBeforeRegister(tc.r), SameCDI(tc.r, true), BootChanged(tc.r)}}
		v.JudgeRegisterEarly(tc.hit)
		if v.Verdict.Value != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, v.Verdict.Value, v.Verdict.Reasons, tc.want)
		}
	}
}

// Only a fail of d11-rebuild-before-register passes register-early.
func TestJudgeRegisterEarlyResults(t *testing.T) {
	r := earlyReset()
	others := []Observation{SameCDI(r, true), BootChanged(r)}
	for _, tc := range []struct {
		name string
		obs  []Observation
		want runjson.VerdictValue
	}{
		{"fail", []Observation{{Kind: "d11-rebuild-before-register", Result: "fail"}}, "PASS"},
		{"a process that never registered", []Observation{{Kind: "d11-rebuild-before-register", Result: "fail",
			Reasons: []runjson.Reason{"acceptance-limit/d11-rebuild-before-register: process 1 " + neverRegistered}}}, "INVALID"},
		{"empty", []Observation{{Kind: "d11-rebuild-before-register"}}, "INVALID"},
		{"misspelled", []Observation{{Kind: "d11-rebuild-before-register", Result: "failed"}}, "INVALID"},
		{"void without a reason", []Observation{{Kind: "d11-rebuild-before-register", Result: "void"}}, "INVALID"},
		{"missing", nil, "INVALID"},
	} {
		v := VariantRun{Observations: slices.Concat(tc.obs, others)}
		v.JudgeRegisterEarly(true)
		if v.Verdict.Value != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, v.Verdict.Value, v.Verdict.Reasons, tc.want)
		}
	}
}

func TestD11Run(t *testing.T) {
	a := Attempt{CaseID: "D11-G1", Series: 3, PlanSHA256: "p", Attempt: 2}
	s := runjson.Seed{Value: 7}
	for _, tc := range []struct {
		purpose runjson.Purpose
		role    runjson.Role
	}{{"formal", "formal"}, {"check", ""}} {
		r, err := D11Run(tc.purpose, a, "prepared", s)
		if err != nil || r.SchemaVersion != runSchema || r.Purpose != tc.purpose || r.Role != tc.role || r.Environment != "lab" || r.Variant != "prepared" ||
			r.Series != 3 || r.Attempt != 2 || r.PlanSHA256 != "p" || r.Seed.Value != 7 {
			t.Errorf("%s: %+v, %v", tc.purpose, r, err)
		}
	}
	if _, err := D11Run("robustness", a, "prepared", s); err == nil {
		t.Error("robustness: no error")
	}
}
