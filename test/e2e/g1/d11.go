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
	"maps"
	"path"
	"slices"

	"k8s.io/dynamic-resource-allocation/kubeletplugin"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Reset is what D11-G1 measured around the reset of worker-a: the claim
// UID and the SHA-256 of its CDI spec and endpoint.json by path before
// the reset, the boot IDs before and after, and the event records of
// dra-voip-node and of the observer.
type Reset struct {
	UID            string
	Files          map[string]string
	Boots          [2]string
	Node, Observer []events.Event
}

// RebuildBeforeRegister judges d11-rebuild-before-register from the
// records of the new boot: before dra-voip-node starts to register,
// each of the claim's files is renamed in, its directory synced and the
// file read back, or, kept with its bytes across the boot, its directory
// synced and the file read back; and the observer sees the spec renamed
// in before the registrar socket is made. A record with a gap in its
// numbers, or one that ends before the register event without a gap, is
// void, and so is an observer that was not ready first, lost a watch or
// events, or restarted, whatever the records show of the order.
func RebuildBeforeRegister(r Reset) Observation {
	c := check{kind: "d11-rebuild-before-register"}
	node := inBoot(r.Node, r.Boots[1])
	for i, e := range node {
		if e.Seq != uint64(i+1) {
			c.voidf("observation-requirement", "event %d of dra-voip-node in boot %s is missing", i+1, r.Boots[1])
			return c.done()
		}
	}
	register := slices.IndexFunc(node, func(e events.Event) bool { return e.Kind == "register" })
	if register < 0 {
		c.voidf("observation-requirement", "dra-voip-node's record of boot %s ends at event %d, before the register event", r.Boots[1], len(node))
		return c.done()
	}
	if watched(&c, inBoot(r.Observer, r.Boots[1]), node[0].Boottime, files.CDIFileName(r.UID)); len(c.void) > 0 {
		return c.done()
	}
	if len(r.Files) != 2 {
		c.voidf("observation-requirement", "the hashes of %d files, not of the CDI spec and endpoint.json", len(r.Files))
	}
	for _, p := range slices.Sorted(maps.Keys(r.Files)) {
		if !rebuilt(node[:register], p) {
			c.fail("dra-voip-node started to register in event %d before %s was written back, its directory synced and the file read back",
				node[register].Seq, p)
		}
	}
	return c.done()
}

// watched checks the observer's record of the boot: ready before
// dra-voip-node's first event, no lost watch or events, no restart, and
// spec renamed into the CDI directory before the registrar socket is
// made. It voids or fails c, never both.
func watched(c *check, record []events.Event, first int64, spec string) {
	var ready, specIn, socket uint64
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
		case specIn == 0 && d.Dir == files.CDIDir && d.Name == spec && slices.Contains(d.Mask, "IN_MOVED_TO"):
			specIn = e.Seq
		case socket == 0 && d.Dir == kubeletplugin.KubeletRegistryDir && d.Name == registrar && slices.Contains(d.Mask, "IN_CREATE"):
			socket = e.Seq
		}
	}
	switch {
	case ready == 0:
		c.voidf("observation-requirement", "the observer's record of the boot has no ready line")
	case specIn == 0 || socket == 0:
		c.voidf("observation-requirement", "the observer saw %s renamed in at line %d and %s made at line %d (0: not seen)", spec, specIn, registrar, socket)
	case socket < specIn:
		c.fail("the observer saw %s made at line %d, before %s was renamed in at line %d", registrar, socket, spec, specIn)
	}
}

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
