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

package g0b

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// netemTap is netem on the media tap of UA's VM, which delays what Src
// sends UA at Port and Port+1.
type netemTap struct {
	Tap, UA  string
	Src, Dst netip.Addr
	Port     uint16
}

// netemTaps are the taps a robustness run of call c with setup su puts
// netem on: at the receiver of each direction its injection cuts, the
// callee for a port block and both UAs for a relay stop, for the media of
// the call's relay.
func netemTaps(t topology.Topology, c g0a.Call, su setup) ([]netemTap, error) {
	var uas []string
	switch {
	case slices.ContainsFunc(su.timed, func(tm g0a.Timed) bool { return tm.Kind == "port-block" }):
		uas = []string{c.Callee}
	case su.stops():
		uas = []string{c.Callee, c.Caller}
	default:
		return nil, errors.New("a robustness run blocks a port or stops a relay")
	}
	relay, err := t.Relay(t.Sets[c.Caller])
	if err != nil {
		return nil, err
	}
	var taps []netemTap
	for _, name := range uas {
		ua, err := t.UA(name)
		if err != nil {
			return nil, err
		}
		vm, err := lab.G0b().HostOf(name)
		if err != nil {
			return nil, err
		}
		taps = append(taps, netemTap{Tap: lab.MediaTap(vm.Name), UA: name, Src: relay.IP, Dst: ua.IP, Port: ua.RTPPort})
	}
	return taps, nil
}

// tcQdiscFile keeps each read of the netem taps' qdiscs and filters.
const tcQdiscFile = "lab/netem/tc-qdisc.json"

// tcRead is a read of a tap's qdiscs and filters, as tc prints them, at
// a stage of the run.
type tcRead struct {
	Stage  string `json:"stage"`
	Tap    string `json:"tap"`
	Qdisc  string `json:"qdisc"`
	Filter string `json:"filter"`
	Error  string `json:"error,omitempty"`
}

// hostNetem is what a run put on the lab host's taps, with each read of
// them.
type hostNetem struct {
	d     Deps
	dir   string
	taps  []netemTap
	reads []tcRead
}

// startNetem puts netem on each of taps once every ua tap has the noqueue
// root it has without netem; why names a tap that does not. For a run
// with taps it returns a netem even when it fails, which removes what it
// put on.
func startNetem(ctx context.Context, d Deps, dir string, taps []netemTap) (*hostNetem, []string, error) {
	var n *hostNetem
	if len(taps) > 0 {
		n = &hostNetem{d: d, dir: dir, reads: []tcRead{}}
	}
	var why []string
	for _, vm := range d.Lab.VMs {
		if vm.Role != lab.RoleUA {
			continue
		}
		tap := lab.MediaTap(vm.Name)
		out, err := d.sudo(ctx, lab.NetemReads(tap)[0]...)
		var k string
		if err == nil {
			k, err = rootQdisc(out)
		}
		if err != nil {
			return n, nil, err
		}
		if k != "noqueue" {
			why = append(why, reason("netem", "%s has a %s root qdisc, not noqueue", tap, k))
		}
	}
	if len(why) > 0 || n == nil {
		return nil, why, nil
	}
	n.read(ctx, "before", taps)
	for _, tp := range taps {
		for i, cmd := range lab.NetemAdd(tp.Tap, tp.Src, tp.Dst, tp.Port) {
			if _, err := d.sudo(ctx, cmd...); err != nil {
				return n, nil, err
			}
			if i == 0 {
				n.taps = append(n.taps, tp)
			}
		}
	}
	n.read(ctx, "attached", n.taps)
	return n, nil, nil
}

// rootQdisc returns the kind of the root qdisc among the qdiscs of tc -j
// qdisc show.
func rootQdisc(qdiscs []byte) (string, error) {
	var qs []struct {
		Kind string `json:"kind"`
		Root bool   `json:"root"`
	}
	if err := json.Unmarshal(qdiscs, &qs); err != nil {
		return "", fmt.Errorf("tc qdisc show: %w", err)
	}
	for _, q := range qs {
		if q.Root {
			return q.Kind, nil
		}
	}
	return "", errors.New("tc qdisc show: no root qdisc")
}

// read reads the qdiscs and filters of taps at stage.
func (n *hostNetem) read(ctx context.Context, stage string, taps []netemTap) {
	for _, tp := range taps {
		reads := lab.NetemReads(tp.Tap)
		q, qerr := n.d.sudo(ctx, reads[0]...)
		f, ferr := n.d.sudo(ctx, reads[1]...)
		r := tcRead{Stage: stage, Tap: tp.Tap, Qdisc: string(q), Filter: string(f)}
		if err := errors.Join(qerr, ferr); err != nil {
			r.Error = err.Error()
		}
		n.reads = append(n.reads, r)
	}
}

// Stop reads the taps after the run, removes the netem, reads them again
// and writes the reads to tc-qdisc.json. It fails if a tap's root is not
// noqueue then.
func (n *hostNetem) Stop(ctx context.Context) error {
	n.read(ctx, "after-run", n.taps)
	var errs []error
	for _, tp := range n.taps {
		if _, err := n.d.sudo(ctx, lab.NetemDel(tp.Tap)...); err != nil {
			errs = append(errs, err)
		}
	}
	n.read(ctx, "removed", n.taps)
	for _, r := range n.reads[len(n.reads)-len(n.taps):] {
		k, err := rootQdisc([]byte(r.Qdisc))
		if err == nil && k != "noqueue" {
			err = fmt.Errorf("%s still has a %s root qdisc", r.Tap, k)
		}
		errs = append(errs, err)
	}
	path := filepath.Join(n.dir, tcQdiscFile)
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		err = lab.WriteRecord(path, n.reads)
	}
	return errors.Join(append(errs, err)...)
}
