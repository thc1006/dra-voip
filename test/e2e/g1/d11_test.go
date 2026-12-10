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
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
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
	return Reset{UID: "c1", Files: map[string]string{d11Spec: "s1", d11Endpoint: "e1"}, Boots: [2]string{"old", "new"},
		Node: rebuildRecord(), Observer: observerRecord()}
}

// registerFirst swaps the spec's rename and the register event of r.
func registerFirst(r *Reset) {
	r.Node[1], r.Node[6] = r.Node[6], r.Node[1]
	r.Node[1].Seq, r.Node[6].Seq = 2, 7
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
		{"the observer ready late", func(r *Reset) { r.Observer = stamp(r.Observer, 1000) }, "void"},
		{"no ready line", func(r *Reset) { r.Observer[3].Kind = "watch" }, "void"},
		{"an overflow", func(r *Reset) { r.Observer[4].Data = []byte(`{"mask":["IN_Q_OVERFLOW"]}`) }, "void"},
		{"a lost watch", func(r *Reset) {
			r.Observer[6].Data = []byte(`{"dir":"/var/lib/kubelet/plugins_registry","mask":["IN_IGNORED"]}`)
		}, "void"},
		{"the observer restarted", func(r *Reset) { r.Observer = append(r.Observer, stamp(record("start", `{"pid":301}`), 90)...) }, "void"},
		{"an observer line missing", func(r *Reset) { r.Observer = slices.Delete(r.Observer, 4, 5) }, "void"},
		{"no socket seen", func(r *Reset) { r.Observer = r.Observer[:7] }, "void"},
		{"register first, the observer ready late", func(r *Reset) { registerFirst(r); r.Observer = stamp(r.Observer, 1000) }, "void"},
		{"register first, an overflow", func(r *Reset) {
			registerFirst(r)
			r.Observer[4].Data = []byte(`{"mask":["IN_Q_OVERFLOW"]}`)
		}, "void"},
		{"the socket first after an overflow", func(r *Reset) {
			r.Observer[4].Data = []byte(`{"mask":["IN_Q_OVERFLOW"]}`)
			r.Observer[5].Data, r.Observer[7].Data = r.Observer[7].Data, r.Observer[5].Data
		}, "void"},
		{"register first, the observer restarted", func(r *Reset) {
			registerFirst(r)
			r.Observer = append(r.Observer, stamp(record("start", `{"pid":301}`), 90)...)
		}, "void"},
	} {
		r := d11Reset()
		tc.change(&r)
		if o := RebuildBeforeRegister(r); o.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
