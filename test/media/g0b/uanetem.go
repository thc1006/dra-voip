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
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/netem"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// NetemFiles are the netem records of a run directory, as run.json lists
// them. A run without them had no netem.
var NetemFiles = []runjson.File{
	{ID: "netem-calibration", Kind: "netem-calibration", Path: netemCalibrationFile},
	{ID: "tc-qdisc", Kind: "tc-qdisc", Path: tcQdiscFile},
}

// StartUANetem puts the netem of the formal runs on the taps of uas, for
// the RTP and RTCP that any relay sends them, and calibrates it, for a
// driver that places its own calls. Each of uas is a UA of d.Topology, for
// its RTP port, or UA:PORT for that port. Nothing may listen on those ports
// yet. The records go to dir/lab/netem as those of a run of g0run do. The
// caller runs stop after the calls; on an error StartUANetem has already
// tried to take its netem off.
func StartUANetem(ctx context.Context, d Deps, dir, runID string, uas []string) (stop func(context.Context) error, err error) {
	why, err := checkLoaded(NetemModules...)
	if err == nil && why != "" {
		err = errors.New(string(why))
	}
	if err != nil {
		return nil, err
	}
	taps, err := uaTaps(d.Topology, uas)
	if err != nil {
		return nil, err
	}
	n, whys, err := labOps{d}.startNetem(ctx, RunContext{Dir: dir, RunID: runID, Item: &Item{Netem: &FormalNetem}}, taps)
	if len(whys) > 0 {
		err = errors.Join(err, errors.New(strings.Join(whys, "; ")))
	}
	if err != nil && n != nil {
		err = errors.Join(err, n.Stop(context.WithoutCancel(ctx)))
	}
	if err != nil {
		return nil, err
	}
	return n.Stop, nil
}

// uaTaps are the taps of uas, as StartUANetem takes them, on t.
func uaTaps(t topology.Topology, uas []string) ([]netemTap, error) {
	var names []string
	ports := map[int]uint16{} // by index in uas
	for i, ua := range uas {
		name, port, ok := strings.Cut(ua, ":")
		if ok {
			n, err := strconv.ParseUint(port, 10, 16)
			if err != nil || n == 0 {
				return nil, fmt.Errorf("%q has no RTP port", ua)
			}
			ports[i] = uint16(n)
		}
		names = append(names, name)
	}
	taps, err := receiverTaps(t, g0a.Call{Caller: names[0]}, names, true)
	for i := range taps {
		taps[i].Port = cmp.Or(ports[i], taps[i].Port)
	}
	return taps, err
}

// UANetemChecks says why the calls in dir did not run under the netem of
// StartUANetem with uas: the calibration did not hold or was of
// another netem, tc printed another netem for a tap, a tap's netem and the
// capture of the tap do not agree on what it delayed, or, for a port of a
// UA, the bridge's capture lacks RTP that the tap's has, there is none, or
// it took another time from the bridge to the tap.
func UANetemChecks(dir string, uas []string) []runjson.Reason {
	why := netemReason(dir)
	var c netemCalibration
	var reads []tcRead
	err := errors.Join(readJSON(filepath.Join(dir, netemCalibrationFile), &c), readJSON(filepath.Join(dir, tcQdiscFile), &reads))
	taps, terr := uaTaps(topology.G0b(), uas)
	if err = errors.Join(err, terr); err != nil {
		return []runjson.Reason{why("%v", err)}
	}
	var out []runjson.Reason
	if nm := (lab.Netem{DelayMs: c.DelayMs, JitterMs: c.JitterMs}); !c.Accepted || nm != FormalNetem {
		out = append(out, why("the calibration of %+v did not hold, or a formal run needs %+v", nm, FormalNetem))
	}
	out = append(out, tapChecks(dir, FormalNetem, reads, taps, why)...)
	bridge, err := allCaptured(dir, lab.MediaBridge)
	if err != nil {
		return append(out, why("%v", err))
	}
	for _, tp := range taps {
		onTap, err := allCaptured(dir, tp.Tap)
		if err != nil {
			continue // tapChecks has it
		}
		dst := netip.AddrPortFrom(tp.Dst, tp.Port)
		var ds []float64
		seen := map[netip.Addr]bool{}
		for _, u := range bridge {
			if _, _, err := rtp.Parse(u.Payload); err == nil && u.Dst == dst && !seen[u.Src.Addr()] {
				seen[u.Src.Addr()] = true
				ds = append(ds, netem.Delays(bridge, onTap, u.Src.Addr(), dst)...)
			}
		}
		if b, n := rtpTo(bridge, dst), rtpTo(onTap, dst); b < n {
			out = append(out, why("%s: the bridge's capture has %d RTP packets to %s, the tap's %d", tp.Tap, b, dst, n))
		}
		if msg := offRange(ds); msg != "" {
			out = append(out, why("%s: to %s, %s", tp.Tap, dst, msg))
		}
	}
	return out
}

// rtpTo returns how many of udps are RTP to dst.
func rtpTo(udps []capture.UDP, dst netip.AddrPort) int {
	n := 0
	for _, u := range udps {
		if _, _, err := rtp.Parse(u.Payload); err == nil && u.Dst == dst {
			n++
		}
	}
	return n
}

// offRange says why the delays ds, in ms, of a call's RTP are not those of
// FormalNetem, or is "": the lab host may send a packet in 100 late.
func offRange(ds []float64) string {
	if len(ds) == 0 {
		return "no RTP is on the bridge and the tap"
	}
	lo, hi := float64(FormalNetem.DelayMs-FormalNetem.JitterMs), float64(FormalNetem.Hold()/time.Millisecond)+1
	off := 0
	for _, d := range ds {
		if d < lo || d > hi {
			off++
		}
	}
	if off*100 > len(ds) {
		return fmt.Sprintf("%d of %d delays are not in %g to %g ms", off, len(ds), lo, hi)
	}
	return ""
}
