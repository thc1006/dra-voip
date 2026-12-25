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
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"path/filepath"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const (
	// callCPort is the RTP port of both UAs in call c.
	callCPort = 4100
	// maxGap is the longest gap in a direction of RTP that docs/cases/g2.md
	// allows a call between scripted UAs.
	maxGap = 300 * time.Millisecond
	// afterReplay is how long call c must run after the last replayed request.
	afterReplay = 5 * time.Second
)

// callUnaffected judges m12-c-unaffected from the start of the replay row
// to that of row 20, on the bridge capture, which has the clock of
// steps.txt: call has no SIP request but an ACK, so its SDP stands too,
// and each UA gets the other's tone from h's block without a gap. Over
// the whole run C has one RelayEpoch epoch and one container of its
// relay. A gap in what a UA sent, or one while the driver stalled, says
// nothing of the relay and voids, as does a capture with holes.
func callUnaffected(dir string, h Handover, call string, rs []replay) g1.Observation {
	fails, voids := sameRelay(dir, h.New)
	f, v, err := replayWindow(dir, h.Block, call, rs)
	if err != nil {
		v = append(v, fmt.Sprintf("call c is not judged: %v", g0a.MaskText(dir, err.Error())))
	}
	return g1.NewObservation("m12-c-unaffected", append(fails, f...), append(voids, v...))
}

// sameRelay judges that claim had one epoch and relay-c one container.
func sameRelay(dir, claim string) (fails, voids []string) {
	epochs, containers := map[string]bool{}, map[string]bool{}
	res, err := g1.Watched[v1alpha1.RelayEpoch](filepath.Join(dir, "watch-relayepochs.json"))
	pods, perr := g1.Watched[corev1.Pod](filepath.Join(dir, "watch-pods-voip-ns2.json"))
	for _, e := range []error{err, perr} {
		if e != nil {
			voids = append(voids, fmt.Sprintf("C's relay is not judged: %v", g0a.MaskText(dir, e.Error())))
		}
	}
	for _, re := range res {
		if re.Spec.ClaimUID == claim {
			epochs[re.Spec.Epoch] = true
		}
	}
	for _, p := range pods {
		for _, c := range p.Status.ContainerStatuses {
			if p.Name == "relay-c" && c.ContainerID != "" {
				containers[c.ContainerID] = true
			}
		}
	}
	for what, ids := range map[string]map[string]bool{"epoch": epochs, "container": containers} {
		switch {
		case len(ids) == 0:
			voids = append(voids, "the watches show no "+what+" of C's relay")
		case len(ids) > 1:
			fails = append(fails, fmt.Sprintf("C's relay had more than one %s: %q", what, slices.Sorted(maps.Keys(ids))))
		}
	}
	slices.Sort(fails)
	slices.Sort(voids)
	return fails, voids
}

// replayWindow judges call's SIP and media in the bridge capture between
// the starts of the replay row and row 20.
func replayWindow(dir, block, call string, rs []replay) (fails, voids []string, err error) {
	steps, at, err := stepTimes(dir)
	if err != nil {
		return nil, nil, err
	}
	i, j := slices.Index(steps, "row replay"), slices.Index(steps, "row 20")
	if i < 0 || j < i {
		return nil, nil, errors.New("steps.txt has no replay row before row 20")
	}
	in := lab.Window{From: at[i], To: at[j]}
	var eos v1alpha1.EndpointOwnershipList
	if err := g2.ReadJSON(dir, "endpointownerships.json", &eos); err != nil {
		return nil, nil, err
	}
	b, err := g2.BlockOf(eos.Items, v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: block}})
	if err != nil {
		return nil, nil, err
	}
	stalls, err := Stalls(filepath.Join(dir, "heartbeat.txt"), in.To)
	if err != nil {
		return nil, nil, err
	}
	udps, st, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	if err != nil {
		return nil, nil, err
	}
	_, holes := captureHoles(dir, "bridge", st)
	voids = holes
	udps = slices.DeleteFunc(udps, func(u capture.UDP) bool { return u.At.Before(in.From) || !u.At.Before(in.To) })

	var last time.Time
	for _, u := range udps {
		if slices.ContainsFunc(rs, func(r replay) bool { return string(r.Sent) == string(u.Payload) }) {
			last = u.At
		}
		m, err := sipmsg.Parse(u.Payload)
		if why := fmt.Sprintf("call c had the request %s during the replay", m.Method); err == nil && m.IsRequest && m.CallID == call && m.Method != "ACK" && !slices.Contains(fails, why) {
			fails = append(fails, why)
		}
	}
	if last.IsZero() || in.To.Sub(last) < afterReplay {
		voids = append(voids, fmt.Sprintf("the bridge capture does not show %v of call c after a replayed request", afterReplay))
	}

	// With a stall or a hole, a gap in what the relay sent may not be the
	// relay's.
	doubt := len(holes) > 0 || slices.ContainsFunc(stalls, func(w lab.Window) bool { return w.From.Before(in.To) && w.To.After(in.From) })
	relay := func(a netip.AddrPort) bool {
		return a.Addr().String() == b.AdvertisedIP && int64(a.Port()) >= b.MediaFirst && int64(a.Port()) <= b.MediaLast
	}
	t := topology.G0b()
	for _, names := range [][2]string{{"ua-a", "ua-b"}, {"ua-b", "ua-a"}} {
		to, err := t.UA(names[0])
		if err != nil {
			return nil, nil, err
		}
		from, err := t.UA(names[1])
		if err != nil {
			return nil, nil, err
		}
		dst, src := netip.AddrPortFrom(to.IP, callCPort), netip.AddrPortFrom(from.IP, callCPort)
		sent := gap(udps, in, func(u capture.UDP) bool { return u.Src == src && relay(u.Dst) })
		got := gap(udps, in, func(u capture.UDP) bool { return relay(u.Src) && u.Dst == dst })
		pcm := samples(udps, in, func(u capture.UDP) bool { return relay(u.Src) && u.Dst == dst })
		peer, own := tone.Frequencies[from.Tone], tone.Frequencies[to.Tone]
		wrong := g0a.CheckTone(pcm, peer, own, g0a.ToneAmplitude)
		switch {
		case g0a.CheckTone(pcm, own, peer, g0a.ToneAmplitude) == nil:
			// Lost packets cannot put its own tone in the peer's place.
			fails = append(fails, fmt.Sprintf("%s hears itself, not %s", names[0], names[1]))
		case sent > maxGap:
			voids = append(voids, fmt.Sprintf("%s sent the relay no RTP for %v", names[1], sent))
		case got > maxGap && doubt:
			voids = append(voids, fmt.Sprintf("%s got no RTP from the relay for %v, with a stall or a hole in the capture", names[0], got))
		case got > maxGap:
			fails = append(fails, fmt.Sprintf("%s got no RTP from the relay for %v", names[0], got))
		case wrong != nil && doubt:
			voids = append(voids, fmt.Sprintf("%s does not hear %s, with a stall or a hole in the capture: %v", names[0], names[1], wrong))
		case wrong != nil:
			fails = append(fails, fmt.Sprintf("%s does not hear %s: %v", names[0], names[1], wrong))
		}
	}
	return fails, voids, nil
}

// samples decodes the PCMU of the RTP in udps for which is holds, each
// packet at its timestamp, as one lost would shift the tone's phase.
func samples(udps []capture.UDP, w lab.Window, is func(capture.UDP) bool) []int16 {
	pcm := make([]int16, w.To.Sub(w.From)*8000/time.Second)
	var first *uint32
	for _, u := range udps {
		h, payload, err := rtp.Parse(u.Payload)
		if err != nil || !is(u) {
			continue
		}
		if first == nil {
			first = &h.Timestamp
		}
		if at := int(int32(h.Timestamp - *first)); at >= 0 && at <= len(pcm) {
			copy(pcm[at:], g711.Decode(nil, payload))
		}
	}
	return pcm
}

// gap is the longest time in w without a datagram of udps for which is
// holds.
func gap(udps []capture.UDP, w lab.Window, is func(capture.UDP) bool) time.Duration {
	longest, last := time.Duration(0), w.From
	for _, u := range udps {
		if is(u) {
			longest, last = max(longest, u.At.Sub(last)), u.At
		}
	}
	return max(longest, w.To.Sub(last))
}
