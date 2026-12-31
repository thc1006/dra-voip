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
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"k8s.io/dynamic-resource-allocation/kubeletplugin"
	drapb "k8s.io/kubelet/pkg/apis/dra/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Reset is what D11-G1 measured around the reset of worker-a: the claim
// UID and the SHA-256 of its CDI spec and endpoint.json by path before
// the reset, and, before and after it, the boot ID in /proc and in the
// Node, the CDI ID kubelet's DRA checkpoint holds for the claim, and
// every ResourceClaim's UID with the device it is allocated, nil if not
// read; the event records of dra-voip-node and of the observer, and
// kubelet's journal of the new boot in journalctl's short-iso-precise
// form; and, in prepared and register-early, the relay's containers before
// the reset, -1 if not counted, and the SHA-256 of the endpoint.json its
// container read after the boot.
type Reset struct {
	UID              string
	Files            map[string]string
	Boots, NodeBoots [2]string
	Checkpoint       [2]string
	Unread           [2]bool // the checkpoint was not read whole
	Claims           [2]map[string]string
	Node, Observer   []events.Event
	Journal          string
	Containers       int
	Container        string
	CDIFS            string // the file system of the CDI directory before the reset
}

// RebuildBeforeRegister judges d11-rebuild-before-register from the
// records of the new boot: before each dra-voip-node process of the boot
// starts to register, each of the claim's files is renamed in, its
// directory synced and the file read back, or, kept with its bytes, its
// directory synced and the file read back; and the observer sees the
// spec renamed in, and not removed, before each registrar socket is
// made, one for each process. A process's record with a gap in its
// numbers, or one that ends before the register event without a gap, is
// void, and so are records without one process for each start of
// dra-voip-node's container in kubelet's journal, and an observer that
// was not ready first, lost a watch or events, or restarted. A process
// whose record is whole up to its register event and shows the wrong order
// fails, whatever the other records show, and so does the boot's last
// process that stopped before that event with an error of rebuilding
// the claim, when kubelet's journal goes on past that stop and shows no
// later start.
func RebuildBeforeRegister(r Reset) Observation {
	c := check{kind: "d11-rebuild-before-register"}
	if r.UID == "" {
		c.voidf("observation-requirement", "the UID of relay-1's claim was not read")
		return c.done()
	}
	procs := byProcess(inBoot(r.Node, r.Boots[1]))
	if len(procs) == 0 {
		c.voidf("observation-requirement", "dra-voip-node has no events in boot %s", r.Boots[1])
		return c.done()
	}
	// Without a process for each start, judging goes on: each process is to
	// rebuild the files itself before it registers, so one that the log
	// lacks does not excuse another that registered first.
	starts, _, last := kubeletLines(r.Journal, `"Event occurred" object="dra-voip-system/dra-voip-node-`,
		`fieldPath="spec.containers{node}"`, `reason="Started"`)
	switch {
	case len(starts) == 0:
		c.voidf("observation-requirement", "kubelet's journal of boot %s shows no start of dra-voip-node's container", r.Boots[1])
	case len(starts) != len(procs):
		c.voidf("observation-requirement", "dra-voip-node's log holds the records of %d processes in boot %s, and kubelet's journal shows %d starts of its container",
			len(procs), r.Boots[1], len(starts))
	}
	for n, node := range procs {
		whole := 0
		for whole < len(node) && node[whole].Seq == uint64(whole+1) {
			whole++
		}
		register := slices.IndexFunc(node[:whole], func(e events.Event) bool { return e.Kind == "register" })
		switch {
		case whole < len(node):
			c.voidf("observation-requirement", "event %d of dra-voip-node's process %d in boot %s is missing", whole+1, n+1, r.Boots[1])
		case register < 0 && n == len(procs)-1 && gaveUp(node[len(node)-1], r.UID, starts, last):
			c.fail("dra-voip-node's process %d, the last in boot %s, %s: %s", n+1, r.Boots[1], neverRegistered, node[len(node)-1].Data)
		case register < 0:
			c.voidf("observation-requirement", "dra-voip-node's process %d in boot %s ends at event %d, before the register event", n+1, r.Boots[1], len(node))
		}
		if register < 0 {
			continue
		}
		for _, p := range slices.Sorted(maps.Keys(r.Files)) {
			if !rebuilt(node[:register], p) {
				c.fail("dra-voip-node's process %d started to register in event %d before %s was written back, its directory synced and the file read back",
					n+1, node[register].Seq, p)
			}
		}
	}
	spec := files.CDIFileName(r.UID)
	// A record that is not whole may lack the rename.
	had := len(c.void) > 0 || slices.ContainsFunc(slices.Concat(procs...), func(e events.Event) bool {
		var d struct{ Path string }
		return (e.Kind == "rename" || e.Kind == "read-back") && json.Unmarshal(e.Data, &d) == nil && d.Path == path.Join(files.CDIDir, spec)
	})
	// dra-voip-node's own record is judged whatever the observer saw. Without
	// its first event, whether the observer was ready before it is not known.
	if procs[0][0].Seq == 1 {
		watched(&c, inBoot(r.Observer, r.Boots[1]), procs[0][0].Boottime, spec, had, len(procs))
	}
	if r.CDIFS != "" && r.CDIFS != "tmpfs" {
		c.voidf("observation-requirement", "%s was on %s before the reset, not on tmpfs, so a spec there outlives it", files.CDIDir, r.CDIFS)
	}
	if len(r.Files) != 2 {
		c.voidf("observation-requirement", "the hashes of %d files, not of the CDI spec and endpoint.json", len(r.Files))
	}
	return c.done()
}

// gaveUp reports whether e is the stop of a dra-voip-node process with an
// error of claim uid, after which no container of it started. starts are the
// starts in kubelet's journal and last its last line, which must come later.
func gaveUp(e events.Event, uid string, starts []time.Time, last time.Time) bool {
	var d struct{ Error string }
	at := time.Unix(0, e.Realtime)
	return e.Kind == "stop" && json.Unmarshal(e.Data, &d) == nil && strings.Contains(d.Error, "claim "+uid+" of block ") &&
		len(starts) > 0 && last.After(at) && !slices.ContainsFunc(starts, func(t time.Time) bool { return t.After(at) })
}

// byProcess splits record by the dra-voip-node process that wrote each
// event, in the order the processes first appear.
func byProcess(record []events.Event) [][]events.Event {
	var out [][]events.Event
	index := map[string]int{}
	for _, e := range record {
		// Events without a process, recorded before it was, are one process.
		i, ok := index[e.Process]
		if !ok {
			i = len(out)
			index[e.Process] = i
			out = append(out, nil)
		}
		out[i] = append(out[i], e)
	}
	return out
}

// watched checks the observer's record of the boot: ready before
// dra-voip-node's first event, no lost watch or events, no restart, and
// the registrar socket made once for each of the n processes, each time
// with spec renamed into the CDI directory and not removed since. A
// rename it did not see voids c if dra-voip-node recorded one, or that it
// kept and read back the spec, or may have (had), and fails it if not. It
// voids or fails c, never both.
func watched(c *check, record []events.Event, first int64, spec string, had bool, n int) {
	var ready, specIn, removed, early, earlyRemoved uint64
	var sockets int
	for i, e := range record {
		if e.Kind == "start" && i > 0 || e.Kind == "stop" {
			c.voidf("observation-requirement", "the observer restarted or stopped at its line %d", i+1)
			return
		}
		if e.Seq != uint64(i+1) {
			c.voidf("observation-requirement", "line %d of the observer is missing", i+1)
			return
		}
		var d struct {
			Dir, Name string
			Mask      []string
		}
		_ = json.Unmarshal(e.Data, &d)
		switch {
		case e.Kind == "ready":
			ready = e.Seq
			if e.Boottime >= first {
				c.voidf("observation-requirement", "the observer was ready at %d ns, not before dra-voip-node's first event at %d ns", e.Boottime, first)
				return
			}
		case e.Kind != "inotify":
		case slices.ContainsFunc(d.Mask, func(m string) bool { return slices.Contains(lost, m) }):
			c.voidf("observation-requirement", "the observer lost a watch or events at line %d: %s %q", e.Seq, d.Dir, d.Mask)
			return
		case d.Dir == files.CDIDir && d.Name == spec && slices.Contains(d.Mask, "IN_MOVED_TO"):
			if specIn == 0 {
				specIn = e.Seq
			}
			removed = 0
		case d.Dir == files.CDIDir && d.Name == spec && (slices.Contains(d.Mask, "IN_DELETE") || slices.Contains(d.Mask, "IN_MOVED_FROM")):
			removed = e.Seq
		case d.Dir == kubeletplugin.KubeletRegistryDir && d.Name == registrar && slices.Contains(d.Mask, "IN_CREATE"):
			sockets++
			if (specIn == 0 || removed != 0) && early == 0 {
				early, earlyRemoved = e.Seq, removed
			}
		}
	}
	switch {
	case ready == 0:
		c.voidf("observation-requirement", "the observer's record of the boot has no ready line")
	case specIn == 0 && had || sockets != n:
		c.voidf("observation-requirement", "the observer saw %s renamed in first at line %d (0: not seen) and %s made %d times, for %d processes of dra-voip-node",
			spec, specIn, registrar, sockets, n)
	case specIn == 0:
		c.fail("the observer saw %s made at line %d and %s %s", registrar, early, spec, neverIn)
	case early != 0 && earlyRemoved == 0:
		c.fail("the observer saw %s made at line %d, before %s was renamed in at line %d", registrar, early, spec, specIn)
	case early != 0:
		c.fail("the observer saw %s made at line %d, after %s was removed at line %d", registrar, early, spec, earlyRemoved)
	}
}

// neverIn is in the reason for a spec that was not written back, which
// says nothing of the order that register-early is to show, and
// neverRegistered in that for a process that stopped before.
const (
	neverIn         = "never renamed in"
	neverRegistered = "stopped before the register event"
)

// registrar is dra-voip-node's socket in the kubelet's plugin registry.
const registrar = endpoint.DriverName + "-reg.sock"

// lost are the inotify events after which the observer may miss others.
var lost = []string{"IN_Q_OVERFLOW", "IN_IGNORED", "IN_DELETE_SELF", "IN_MOVE_SELF", "IN_UNMOUNT"}

// inBoot returns the events of record in boot.
func inBoot(record []events.Event, boot string) []events.Event {
	var out []events.Event
	for _, e := range record {
		if e.BootID == boot {
			out = append(out, e)
		}
	}
	return out
}

// rebuilt reports whether record syncs p's directory and reads p back
// after the last rename of p, if any.
func rebuilt(record []events.Event, p string) bool {
	var synced, read bool
	for _, e := range record {
		var d struct{ Path, Dir string }
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "rename" && d.Path == p:
			synced, read = false, false
		case e.Kind == "dir-fsync" && d.Dir == path.Dir(p):
			synced = true
		case e.Kind == "read-back" && d.Path == p:
			read = true
		}
	}
	return synced && read
}

// BootChanged judges d11-boot-id-changed: worker-a's boot ID in /proc and
// in its Node changed across the reset. Otherwise, or when one was not
// read, no reboot is shown, and it is void.
func BootChanged(r Reset) Observation {
	c := check{kind: "d11-boot-id-changed"}
	for _, b := range [][2]string{r.Boots, r.NodeBoots} {
		switch {
		case b[0] == "" || b[1] == "":
			c.voidf("observation-requirement", "worker-a's boot ID was not read: %q, then %q", b[0], b[1])
		case b[0] == b[1]:
			c.voidf("environment-assumption", "worker-a's boot ID was %q, then %q: no reboot shown", b[0], b[1])
		}
	}
	return c.done()
}

// SameCDI judges d11-same-cdi: kubelet's DRA checkpoint holds the claim's
// CDI ID across the reset, and dra-voip-node reads each file back in the
// new boot with the bytes it had before. In prepared, the Prepares
// kubelet sends after the boot also get the CDI ID, and the relay's
// container reads the same endpoint.json. A checkpoint from before the
// reset without the claim, or in prepared a relay with containers then,
// voids it whatever else it sees. When either was not read, it is void
// too, but the bytes and the Prepares are still judged. A Prepare refused
// because the block is Quarantined is void when the containers were not
// counted: a relay that was Starting at the reset leaves it so.
func SameCDI(r Reset, prepared bool) Observation {
	c := check{kind: "d11-same-cdi"}
	if r.UID == "" {
		c.voidf("observation-requirement", "the UID of relay-1's claim was not read")
		return c.done()
	}
	want := files.CDIID(r.UID)
	switch {
	case r.Unread[0]:
		c.voidf("observation-requirement", "kubelet's DRA checkpoint before the reset was not read")
	case r.Checkpoint[0] != want:
		c.voidf("environment-assumption", "kubelet's DRA checkpoint held %q for claim %s before the reset, not %s", r.Checkpoint[0], r.UID, want)
	}
	switch {
	case prepared && r.Containers < 0:
		c.voidf("observation-requirement", "the relay's containers were not counted before the reset")
	case prepared && r.Containers > 0:
		c.voidf("environment-assumption", "the relay had %d containers before the reset, not none", r.Containers)
	}
	if !r.Unread[0] && r.Checkpoint[0] != want || prepared && r.Containers > 0 {
		return c.done()
	}
	switch {
	case r.Unread[0]: // The claim may not have been in it.
	case r.Unread[1]:
		c.voidf("observation-requirement", "kubelet's DRA checkpoint after the reset was not read")
	case r.Checkpoint[1] != want:
		c.fail("kubelet's DRA checkpoint holds %q for claim %s after the reset, not %s", r.Checkpoint[1], r.UID, want)
	}
	if len(r.Files) != 2 {
		c.voidf("observation-requirement", "the hashes of %d files, not of the CDI spec and endpoint.json", len(r.Files))
	}
	node := inBoot(r.Node, r.Boots[1])
	for _, p := range slices.Sorted(maps.Keys(r.Files)) {
		switch got := readBack(node, p); got {
		case "":
			c.voidf("observation-requirement", "dra-voip-node did not read %s back in boot %s", p, r.Boots[1])
		case r.Files[p]:
		default:
			c.fail("%s read back as %s, not %s as before the reset", p, got, r.Files[p])
		}
	}
	if !prepared {
		return c.done()
	}
	again := PreparedAgain(node, r.UID)
	if len(again) == 0 {
		c.voidf("observation-requirement", "kubelet did not prepare claim %s again in boot %s", r.UID, r.Boots[1])
	}
	for i, got := range again {
		switch {
		case got == want:
		case r.Containers < 0 && strings.HasSuffix(got, " is Quarantined"):
			c.voidf("observation-requirement", "Prepare %d of claim %s after the boot gave %s, as it would for a relay that was Starting at the reset", i+1, r.UID, got)
		default:
			c.fail("Prepare %d of claim %s after the boot gave %s, not %s", i+1, r.UID, got, want)
		}
	}
	endpoint := path.Join(files.ClaimsDir, r.UID, files.EndpointName)
	switch {
	case r.Container == "":
		c.voidf("observation-requirement", "the relay's container did not read %s", files.EndpointName)
	case r.Files[endpoint] != "" && r.Container != r.Files[endpoint]:
		c.fail("the relay's container read an %s of SHA-256 %s, not %s as before the reset", files.EndpointName, r.Container, r.Files[endpoint])
	}
	return c.done()
}

// readBack returns the SHA-256 of the last read-back of p in record.
func readBack(record []events.Event, p string) string {
	var sum string
	for _, e := range record {
		var d struct{ Path, SHA256 string }
		if e.Kind == "read-back" && json.Unmarshal(e.Data, &d) == nil && d.Path == p {
			sum = d.SHA256
		}
	}
	return sum
}

// NoNewAllocation judges d11-no-new-allocation: after the reset there is
// no ResourceClaim that was not there before, and none is allocated
// another device.
func NoNewAllocation(r Reset) Observation {
	c := check{kind: "d11-no-new-allocation"}
	if len(r.Claims[0]) == 0 || r.Claims[1] == nil {
		c.voidf("observation-requirement", "%d ResourceClaims were listed before the reset; the list after it was read: %t", len(r.Claims[0]), r.Claims[1] != nil)
		return c.done()
	}
	for _, uid := range slices.Sorted(maps.Keys(r.Claims[1])) {
		before, ok := r.Claims[0][uid]
		switch after := r.Claims[1][uid]; {
		case !ok:
			c.fail("claim %s, allocated %q, is new after the reset", uid, after)
		case after != before:
			c.fail("claim %s was allocated %q before the reset, then %q", uid, before, after)
		}
	}
	return c.done()
}

// BootQuarantined judges d11-boot-change, in D11's serving: after the
// reset, block, relay-1's Serving block, has a BlockQuarantine of reason
// BootChange. quarantines is nil if not read.
func BootQuarantined(block string, quarantines []v1alpha1.BlockQuarantine) Observation {
	c := check{kind: "d11-boot-change"}
	if block == "" || quarantines == nil {
		c.voidf("observation-requirement", "relay-1's block is %q; the BlockQuarantines after the reset were read: %t", block, quarantines != nil)
		return c.done()
	}
	var reasons []string
	for _, q := range quarantines {
		if q.Spec.Block == block {
			reasons = append(reasons, q.Spec.Reason)
		}
	}
	if !slices.Contains(reasons, "BootChange") {
		c.fail("block %q has quarantines %q after the reset, none for BootChange", block, reasons)
	}
	return c.done()
}

// RelayNotRestarted judges d11-relay-not-restarted, in D11's serving: no
// container of relay-1 ran in the new boot. after counts them once
// dra-voip-node registered, end after call 2 ended, since kubelet may try
// the Pod again only about a minute later; -1 if not counted. before, from
// the boot before, shows that the count finds relay-1.
func RelayNotRestarted(before, after, end int) Observation {
	c := check{kind: "d11-relay-not-restarted"}
	if after > 0 || end > 0 {
		c.fail("relay-1 ran containers in the new boot: %d when dra-voip-node registered, %d after call 2 ended", after, end)
	}
	if before < 1 {
		c.voidf("observation-requirement", "the count of relay-1's containers before the reset is %d, so a 0 after it shows nothing", before)
	}
	if after < 0 || end < 0 {
		c.voidf("observation-requirement", "relay-1's containers in the new boot were not counted twice: %d, %d", after, end)
	}
	return c.done()
}

// CallCarried judges d11-call-carried, the setup of D11's serving: at the
// reset call 2 was in progress, and relay-1's block still counted packets,
// from first to last a second later, each -1 if not read. Its void hides
// no failure of call 1 or of the reset.
func CallCarried(running bool, first, last int64) Observation {
	c := check{kind: "d11-call-carried"}
	if !running || first < 0 || last <= first {
		c.voidf("observation-requirement", "at the reset call 2 was in progress %v and relay-1's block had counted %d packets, a second before %d", running, last, first)
	}
	return c.done()
}

// Replay is C5 of D11-G1: relay-r's claim, whether state.db from before the
// reset holds its revocation or, if Unread, could not tell, the reply to its
// Prepare sent again after the boot, and, if Checked, whether worker-a then
// had a block held by it, its CDI spec or its config directory.
type Replay struct {
	UID                           string
	Revoked, Unread               bool
	Reply                         []byte
	Holder, Spec, Config, Checked bool
}

// RevokedReplayRejected judges d11-revoked-replay-rejected: the Prepare
// of a claim revoked before the reset is refused after it by item 2,
// ClaimRevoked, and leaves no holder, spec or config directory. Without
// the revocation in state.db before the reset it is void whatever the
// reply.
func RevokedReplayRejected(r Replay) Observation {
	c := check{kind: "d11-revoked-replay-rejected"}
	switch {
	case r.Unread:
		c.voidf("observation-requirement", "there is no usable copy of state.db before the reset with the revocation of claim %q", r.UID)
		return c.done()
	case !r.Revoked:
		c.voidf("environment-assumption", "the revocation of claim %s is not in state.db before the reset", r.UID)
		return c.done()
	}
	var reply drapb.NodePrepareResourcesResponse
	err := json.Unmarshal(r.Reply, &reply)
	switch got := reply.Claims[r.UID]; {
	case err != nil || got == nil:
		c.voidf("observation-requirement", "no reply for claim %s: %s", r.UID, r.Reply)
	case got.Error == "":
		c.fail("the Prepare of the revoked claim %s succeeded after the boot: %s", r.UID, r.Reply)
	case !strings.Contains(got.Error, "ClaimRevoked"):
		c.fail("the Prepare of the revoked claim %s was refused for another reason: %q", r.UID, got.Error)
	}
	if !r.Checked {
		c.voidf("observation-requirement", "worker-a's state.db, CDI spec and config directory were not all read after the Prepare of claim %s", r.UID)
	}
	if r.Holder || r.Spec || r.Config {
		c.fail("after the Prepare, claim %s holds a block %v, has a CDI spec %v and a config directory %v", r.UID, r.Holder, r.Spec, r.Config)
	}
	return c.done()
}

// Forcing is C6 of D11-G1, in starting and in D11's serving: the relay's
// block and its state after the boot, the new claim that was allocated the
// device Written, what dra-voip-node's Prepares of it gave (see
// PreparedAgain), whether worker-a's state.db was read after them (Stored)
// and, if Checked, whether a block there was held by the claim and worker-a
// had its CDI spec or its config directory.
type Forcing struct {
	Block, State, UID, Written string
	Results                    []string
	Stored, Checked            bool
	Holder, Spec, Config       bool
}

// QuarantinedRejected judges d11-quarantined-new-uid-rejected: the block
// of a relay that was Starting across the boot is Quarantined, and every
// Prepare of a new claim allocated it is refused by item 3 or 4,
// BlockHeld or BlockNotAvailable, leaving no holder, spec or config
// directory. An allocation not written to the block voids it.
func QuarantinedRejected(f Forcing) Observation {
	c := check{kind: "d11-quarantined-new-uid-rejected"}
	switch {
	case f.UID == "" || f.Block == "":
		c.voidf("observation-requirement", "the new claim %q or the relay's block %q was not read", f.UID, f.Block)
		return c.done()
	case f.Written != f.Block:
		c.voidf("environment-assumption", "claim %s was allocated %q, not the relay's block %s", f.UID, f.Written, f.Block)
		return c.done()
	}
	if len(f.Results) == 0 {
		c.voidf("observation-requirement", "dra-voip-node got no Prepare of claim %s", f.UID)
	}
	for i, res := range f.Results {
		switch {
		case !strings.HasPrefix(res, "error: "):
			c.fail("Prepare %d of claim %s gave %s", i+1, f.UID, res)
		case !strings.Contains(res, "BlockHeld") && !strings.Contains(res, "BlockNotAvailable"):
			c.fail("Prepare %d of claim %s was refused by neither item 3 nor item 4: %q", i+1, f.UID, res)
		}
	}
	if !f.Checked {
		c.voidf("observation-requirement", "worker-a's state.db, CDI spec and config directory were not all read after the Prepares of claim %s", f.UID)
	}
	if f.Stored && f.State != "Quarantined" {
		c.fail("block %s is %q after the boot, not Quarantined", f.Block, f.State)
	}
	if f.Holder || f.Spec || f.Config {
		c.fail("claim %s holds a block %v, has a CDI spec %v and a config directory %v", f.UID, f.Holder, f.Spec, f.Config)
	}
	return c.done()
}

// JudgeD11 sets the verdict of D11-G1's starting and prepared and of
// D11's serving. It is INVALID when the evidence shows that the setup or
// the reset g1.md requires did not happen, whatever the observations show;
// otherwise as Judge.
func (r *VariantRun) JudgeD11() {
	voids := slices.DeleteFunc(d11Voids(r.Observations), func(v runjson.Reason) bool { return !strings.HasPrefix(string(v), "environment-assumption/") })
	if len(voids) > 0 {
		r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: voids}
		return
	}
	r.Judge()
}

// JudgeRegisterEarly sets the verdict of D11-G1's register-early, whose
// fault point, if hit, makes dra-voip-node register before the rebuild:
// PASS only when d11-rebuild-before-register fails. It is INVALID when the
// point was not hit, when the observation is missing, has another result or
// fails for a spec never written back or a process that never registered, as
// the check then did not see the order, or when anything is void. What else fails is recorded only.
func (r *VariantRun) JudgeRegisterEarly(hit bool) {
	voids := d11Voids(r.Observations)
	if !hit {
		voids = append(voids, "environment-assumption/d11-rebuild-before-register: the fault point start/register-early was not hit")
	}
	judged := false
	for _, o := range r.Observations {
		if o.Kind != "d11-rebuild-before-register" {
			continue
		}
		judged = true
		if o.Result != "fail" || slices.ContainsFunc(o.Reasons, func(r runjson.Reason) bool {
			return strings.Contains(string(r), neverIn) || strings.Contains(string(r), neverRegistered)
		}) {
			voids = append(voids, runjson.Reason(fmt.Sprintf("observation-requirement/d11-rebuild-before-register: the check did not see dra-voip-node register before the rebuild: its result is %+q", o.Result)))
		}
	}
	if !judged {
		voids = append(voids, "observation-requirement/d11-rebuild-before-register: the run has no such observation")
	}
	r.Verdict = &runjson.Verdict{Value: "PASS"}
	if len(voids) > 0 {
		r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: voids}
	}
}

// d11Voids returns every reason of obs but those of a fail.
func d11Voids(obs []Observation) []runjson.Reason {
	var voids []runjson.Reason
	for _, o := range obs {
		for _, reason := range o.Reasons {
			if !strings.HasPrefix(string(reason), "acceptance-limit/") {
				voids = append(voids, reason)
			}
		}
	}
	return voids
}

// D11Run is the run.json of a lab case's variant v in attempt a before it
// runs. A formal run counts for the case's verdict; a check run does not.
func D11Run(purpose runjson.Purpose, a Attempt, v string, s runjson.Seed) (runjson.Run, error) {
	r := runjson.Run{SchemaVersion: runSchema, CaseID: a.CaseID, Variant: runjson.Variant(v), Attempt: a.Attempt, Series: a.Series, PlanSHA256: a.PlanSHA256,
		Purpose: purpose, Environment: "lab", Seed: &s}
	switch purpose {
	case "formal":
		r.Role = "formal"
	case "check":
	default:
		return r, fmt.Errorf("purpose %q is not formal or check", purpose)
	}
	return r, nil
}
