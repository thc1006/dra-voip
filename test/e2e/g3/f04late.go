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

package g3

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/faults"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// lateNew are the UAs of the call through relay-2.
var lateNew = []string{"ua-c", "ua-d"}

// f04Late is f04-late, what a run of test/e2e/g3/f04late.sh in dir did with
// the late packets, in its reasons: for each UA of the first call, how many
// reached its relay port while the second call held it, how many the relay
// sent on, and how many the second call's UAs got. It is void when the late
// packets did not last from before the second call had the port until its
// BYE, or when a file of the run is missing or may lack a packet. It never
// fails, as F04 only records what happens to these packets.
func f04Late(dir string) g1.Observation {
	const kind = "f04-late"
	var voids, notes []string
	check := func(err error) {
		if err != nil {
			voids = append(voids, err.Error())
		}
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil && len(b) == 0 {
			err = errors.New(name + " is empty")
		}
		check(err)
		return strings.TrimSpace(string(b))
	}
	learning, strict := strings.CutSuffix(read("media.txt"), " strict")
	notes = append(notes, fmt.Sprintf("endpoint learning %q, strict source %t", learning, strict))
	relay, err := lateRelay(dir)
	check(err)
	udps, st, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	check(err)
	_, holes := g2.CaptureHoles(dir, "bridge", st)
	voids = append(voids, holes...)
	notes = append(notes, fmt.Sprintf("sipcase of the second call exited with %q", read("new.exit")))
	var got [2][]sip.Packet
	for i, ua := range lateNew {
		out := filepath.Join("new", ua, "out")
		got[i], err = sip.ReadPackets(filepath.Join(dir, out, "rtp-in.tsv"))
		if err == nil && len(got[i]) == 0 {
			err = errors.New(filepath.Join(out, "rtp-in.tsv") + ": no packets")
		}
		check(err)
		// A UA that did not end may have packets that it did not write.
		read(filepath.Join(out, "exit-status"))
	}
	var old []uint32
	for _, ua := range []string{"ua-a", "ua-b"} {
		sent, err := sip.ReadPackets(filepath.Join(dir, "first", ua, "out", "rtp-out.tsv"))
		if err == nil && len(sent) == 0 {
			err = errors.New("rtp-out.tsv: no packets")
		}
		if err != nil {
			voids = append(voids, fmt.Sprintf("%s: the first call: %v", ua, err))
			continue
		}
		old = append(old, sent[0].SSRC)
		note, err := lateFrom(dir, ua, sent[0], relay, udps, got)
		if err != nil {
			voids = append(voids, fmt.Sprintf("%s: %v", ua, err))
			continue
		}
		notes = append(notes, note)
	}
	if len(old) == 2 {
		own := func(p sip.Packet) bool { return !slices.Contains(old, p.SSRC) }
		notes = append(notes, fmt.Sprintf("of each other's media ua-c got %d packets and ua-d %d", count(got[0], own), count(got[1], own)))
	}
	o := g1.NewObservation(kind, nil, voids)
	for _, n := range notes {
		o.Reasons = append(o.Reasons, runjson.Reason("derivation/"+kind+": "+n))
	}
	return o
}

func count(ps []sip.Packet, is func(sip.Packet) bool) (n int) {
	for _, p := range ps {
		if is(p) {
			n++
		}
	}
	return n
}

// lateFrom says what became of ua's packets of the first call, such as
// sent, that the injection point sent again.
func lateFrom(dir, ua string, sent sip.Packet, relay topology.Relay, udps []capture.UDP, got [2][]sip.Packet) (string, error) {
	began, err := firstSent(filepath.Join(dir, "replay-"+ua+".txt"))
	if err != nil {
		return "", err
	}
	// Without what ua itself sent, a packet has one arrival at the relay.
	late := slices.DeleteFunc(slices.Clone(udps), func(u capture.UDP) bool { return u.Src == sent.From && u.At.Before(began) })
	var addrs []netip.Addr
	for _, n := range lateNew {
		a, err := topology.G0b().UA(n)
		if err != nil {
			return "", err
		}
		addrs = append(addrs, a.IP)
	}
	r := faults.PortReuse(late, relay, sent.From, addrs)
	if r.NotCovered != "" {
		return "", errors.New(r.NotCovered)
	}
	if !slices.ContainsFunc(udps, func(u capture.UDP) bool {
		m, err := sipmsg.Parse(u.Payload)
		return err == nil && m.IsRequest && m.Method == "BYE" && m.CallID == r.Reuse.Later.CallID
	}) {
		return "", errors.New("the capture has no BYE of the second call")
	}
	arrived := slices.DeleteFunc(late, func(u capture.UDP) bool { return u.Src != r.Old || u.Dst != r.OldPort })
	if first, last := arrived[0].At, arrived[len(arrived)-1].At; first.After(r.Reuse.Later.At) || last.Before(r.LaterEnd) {
		return "", fmt.Errorf("the late packets came from %s to %s, not all through the second call, from %s to %s", first, last, r.Reuse.Later.At, r.LaterEnd)
	}
	learned := "the relay got no packet of the second call on it"
	if !r.Learned.IsZero() {
		learned = fmt.Sprintf("%d of these had come after the second call's first packet on it", r.ForwardedAfter)
	}
	its := func(p sip.Packet) bool { return p.SSRC == sent.SSRC }
	return fmt.Sprintf("%d late packets of %s reached port %d while the second call held it, and the relay sent on %d; %s; ua-c got %d and ua-d %d",
		r.Stale, ua, r.OldPort.Port(), r.Forwarded, learned, count(got[0], its), count(got[1], its)), nil
}

// lateRelay returns the block that both relays of the run had.
func lateRelay(dir string) (topology.Relay, error) {
	var claims [2]resourceapi.ResourceClaim
	var eos v1alpha1.EndpointOwnershipList
	err := errors.Join(readJSON(filepath.Join(dir, "claim-1.json"), &claims[0]), readJSON(filepath.Join(dir, "claim-2.json"), &claims[1]),
		readJSON(filepath.Join(dir, "endpointownerships.json"), &eos))
	if err != nil {
		return topology.Relay{}, err
	}
	var blocks [2]string
	for i, c := range claims {
		if c.Status.Allocation == nil || len(c.Status.Allocation.Devices.Results) != 1 {
			return topology.Relay{}, fmt.Errorf("claim-%d.json: the claim has not one allocated device", i+1)
		}
		blocks[i] = c.Status.Allocation.Devices.Results[0].Device
	}
	if claims[0].UID == claims[1].UID || blocks[0] != blocks[1] {
		return topology.Relay{}, fmt.Errorf("claims %s and %s have the blocks %s and %s, not two claims one block", claims[0].UID, claims[1].UID, blocks[0], blocks[1])
	}
	for _, eo := range eos.Items {
		for _, b := range eo.Spec.Blocks {
			if ip, err := netip.ParseAddr(b.AdvertisedIP); err == nil && b.Name == blocks[0] {
				return topology.Relay{Host: topology.Host{Name: "relay", IP: ip}, MediaMin: uint16(b.MediaFirst), MediaMax: uint16(b.MediaLast)}, nil
			}
		}
	}
	return topology.Relay{}, fmt.Errorf("no EndpointOwnership has block %s", blocks[0])
}
