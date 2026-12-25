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

package g2

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/internal/relay"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// SharedRelay is one of M03's two relays on one worker: its Pod and
// claim, its block and the block's local address, the processes of its
// container listed before and after the scans, the listings that are not
// whole, RTPengine's argv, and its offer: why nothing shows whether the
// gate replied ok, or that it did not.
type SharedRelay struct {
	Pod           corev1.Pod
	Claim         resourceapi.ResourceClaim
	Block         v1alpha1.BlockEntry
	LocalIP       string
	Before, After []Process
	Unlisted      []string
	Argv          []string
	Unknown       string
	Refused       string
}

// Scan is a listing of a worker's sockets, the exit status of ss, and why
// the listing is not whole, or "".
type Scan struct {
	Sockets []Socket
	RC      int
	Cut     string
}

// Shared is what M03's run left: its two relays and the scans of their
// worker by name, idle before the offers and offers while they are open.
type Shared struct {
	Relays [2]SharedRelay
	Scans  map[string]Scan
}

// m03Scans are the scans M03 judges.
var m03Scans = []string{"idle", "offers"}

// listingEnd is the last line of a listing that m03.sh took in full.
var listingEnd = regexp.MustCompile(`(^|\n)# at \d+ rc 0\n$`)

// holds reports whether a process of r, listed before or after the scans,
// holds k, one named comm unless comm is "".
func (r SharedRelay) holds(k Socket, comm string) bool {
	return slices.ContainsFunc(k.Holders, func(h Process) bool {
		return slices.ContainsFunc(slices.Concat(r.Before, r.After), func(p Process) bool {
			return p.PID == h.PID && (comm == "" || p.Comm == comm)
		})
	})
}

// rtpengines returns how many rtpengines ps lists.
func rtpengines(ps []Process) int {
	n := 0
	for _, p := range ps {
		if p.Comm == "rtpengine" {
			n++
		}
	}
	return n
}

// held returns the sockets of s that r holds, as holds does.
func (r SharedRelay) held(s Scan, comm string) []Socket {
	var out []Socket
	for _, k := range s.Sockets {
		if r.holds(k, comm) {
			out = append(out, k)
		}
	}
	return out
}

// inMedia reports whether k is a UDP socket on r's media ports.
func (r SharedRelay) inMedia(k Socket) bool {
	host, port := k.hostPort(k.Local)
	return k.Netid == "udp" && host == r.LocalIP && int64(port) >= r.Block.MediaFirst && int64(port) <= r.Block.MediaLast
}

// onPorts reports whether k's local or peer address is on r's gate,
// backend or media ports, at r's address or any.
func (r SharedRelay) onPorts(k Socket) bool {
	for _, addr := range []string{k.Local, k.Peer} {
		host, port := k.hostPort(addr)
		wild := host == "*" || host == "0.0.0.0" || host == "[::]"
		switch {
		case k.Netid == "tcp" && (host == "127.0.0.1" || wild) && port == int(r.Block.RelayBackend.Port):
			return true
		case k.Netid == "udp" && (host == r.LocalIP || wild) &&
			(port == int(r.Block.GateIngress.Port) || int64(port) >= r.Block.MediaFirst && int64(port) <= r.Block.MediaLast):
			return true
		}
	}
	return false
}

// SharedOwners judges m03-owners: the relays do not have the same block or
// device of their node.
func SharedOwners(s Shared) g1.Observation {
	var fails []string
	a, b := s.Relays[0], s.Relays[1]
	if a.Pod.Spec.NodeName == b.Pod.Spec.NodeName {
		if a.Block.Name != "" && a.Block.Name == b.Block.Name {
			fails = append(fails, fmt.Sprintf("both relays have block %s", a.Block.Name))
		}
		_, da := claimDevice(a.Claim)
		if _, db := claimDevice(b.Claim); da != "" && da == db {
			fails = append(fails, fmt.Sprintf("both claims have device %s", da))
		}
	}
	return g1.NewObservation("m03-owners", fails, nil)
}

// SharedPlacement judges m03-precondition: both relays are Ready on one
// node, each with one device and its block.
func SharedPlacement(s Shared) g1.Observation {
	var voids []string
	a, b := s.Relays[0], s.Relays[1]
	for _, r := range s.Relays {
		if !podReady(r.Pod) {
			voids = append(voids, fmt.Sprintf("%s is not Ready", r.Pod.Name))
		}
		if _, d := claimDevice(r.Claim); d == "" {
			voids = append(voids, fmt.Sprintf("claim %s has not one device", r.Claim.Name))
		}
		if r.Block.Name == "" {
			voids = append(voids, fmt.Sprintf("no block of %s's claim", r.Pod.Name))
		}
	}
	if a.Pod.Spec.NodeName == "" || a.Pod.Spec.NodeName != b.Pod.Spec.NodeName {
		voids = append(voids, fmt.Sprintf("the relays run on nodes %q and %q, not on one", a.Pod.Spec.NodeName, b.Pod.Spec.NodeName))
	}
	return g1.NewObservation("m03-precondition", nil, voids)
}

// SharedScans judges m03-scan: each relay ran one voip-relay and one
// RTPengine throughout and replied ok to its offer, and each scan shows
// its RTPengine's sockets, with the offers open those of media too. It is
// void when an offer was not sent, a scan failed, was cut or names no
// holder of any socket or of a UDP or listening socket on a relay's ports,
// or when a listing, a journal or an argv was not read.
func SharedScans(s Shared) g1.Observation {
	var fails, voids []string
	for _, r := range s.Relays {
		// A readiness probe comes and goes between the listings.
		var comms []string
		for _, p := range r.Before {
			if slices.Contains(r.After, p) {
				comms = append(comms, p.Comm)
			}
		}
		if len(r.Unlisted) > 0 {
			voids = append(voids, r.Unlisted...)
		} else if slices.Sort(comms); !slices.Equal(comms, []string{"rtpengine", "voip-relay"}) {
			fails = append(fails, fmt.Sprintf("%s ran %q before and after the scans, not one rtpengine and one voip-relay", r.Pod.Name, comms))
		}
		if r.Unknown != "" {
			voids = append(voids, fmt.Sprintf("%s's offer: %s", r.Pod.Name, r.Unknown))
		}
		if r.Refused != "" {
			fails = append(fails, fmt.Sprintf("%s's offer: %s", r.Pod.Name, r.Refused))
		}
		if len(r.Argv) < 2 {
			voids = append(voids, fmt.Sprintf("no argv of %s's rtpengine", r.Pod.Name))
		}
	}
	for _, name := range m03Scans {
		sc, ok := s.Scans[name]
		for _, k := range sc.Sockets {
			if slices.ContainsFunc(k.Holders, func(p Process) bool { return p.Comm == "rtpengine" }) &&
				!s.Relays[0].holds(k, "rtpengine") && !s.Relays[1].holds(k, "rtpengine") &&
				len(s.Relays[0].Unlisted)+len(s.Relays[1].Unlisted) == 0 {
				fails = append(fails, fmt.Sprintf("scan %s shows %s %s of an rtpengine that neither relay's listings have", name, k.Netid, k.Local))
			}
		}
		if sc.Cut != "" {
			voids = append(voids, fmt.Sprintf("scan %s: %s", name, sc.Cut))
			continue
		}
		if !ok || sc.RC != 0 {
			voids = append(voids, fmt.Sprintf("scan %s did not run or ss exited %d", name, sc.RC))
			continue
		}
		if !slices.ContainsFunc(sc.Sockets, func(k Socket) bool { return len(k.Holders) > 0 }) {
			voids = append(voids, fmt.Sprintf("scan %s names no holder of a socket", name))
			continue
		}
		for _, r := range s.Relays {
			for _, k := range sc.Sockets {
				if len(k.Holders) == 0 && (k.Netid == "udp" || k.listens()) && r.onPorts(k) {
					voids = append(voids, fmt.Sprintf("scan %s names no holder of %s %s, on %s's ports", name, k.Netid, k.Local, r.Pod.Name))
				}
			}
			held := r.held(sc, "rtpengine")
			if len(held) == 0 && len(r.Unlisted) == 0 {
				fails = append(fails, fmt.Sprintf("scan %s shows no socket of %s's rtpengine", name, r.Pod.Name))
			}
			if name == "offers" && r.Unknown == "" && len(r.Unlisted) == 0 && !slices.ContainsFunc(held, r.inMedia) {
				fails = append(fails, fmt.Sprintf("scan offers shows no media socket of %s", r.Pod.Name))
			}
		}
	}
	return g1.NewObservation("m03-scan", fails, voids)
}

// SharedConfig judges m03-config: the blocks' gates, backends and media
// ports do not overlap, and each relay runs one RTPengine, with exactly
// the argv of its block, which names no config file and no listener but
// its backend.
func SharedConfig(s Shared) g1.Observation {
	var fails []string
	a, b := s.Relays[0].Block, s.Relays[1].Block
	overlap := a.GateIngress == b.GateIngress || a.RelayBackend.Port == b.RelayBackend.Port ||
		s.Relays[0].LocalIP == s.Relays[1].LocalIP && a.MediaFirst <= b.MediaLast && b.MediaFirst <= a.MediaLast
	for i, r := range s.Relays {
		g, o := r.Block.GateIngress, s.Relays[1-i]
		if g.BindIP == o.LocalIP && int64(g.Port) >= o.Block.MediaFirst && int64(g.Port) <= o.Block.MediaLast {
			overlap = true
		}
	}
	if overlap {
		fails = append(fails, fmt.Sprintf("blocks %s and %s overlap: %+v, %+v", a.Name, b.Name, a, b))
	}
	for _, r := range s.Relays {
		if n := max(rtpengines(r.Before), rtpengines(r.After)); n > 1 {
			fails = append(fails, fmt.Sprintf("%s runs %d rtpengines", r.Pod.Name, n))
		}
		// m03-scan voids a run without the argv.
		if len(r.Argv) < 2 {
			continue
		}
		want := []string{"--config-file=none", "--foreground", "--log-stderr", "--table=-1",
			"--interface=" + r.LocalIP + "!" + r.Block.AdvertisedIP,
			fmt.Sprintf("--port-min=%d", r.Block.MediaFirst), fmt.Sprintf("--port-max=%d", r.Block.MediaLast),
			fmt.Sprintf("--listen-tcp-ng=127.0.0.1:%d", r.Block.RelayBackend.Port)}
		if !slices.Equal(r.Argv[1:], want) {
			fails = append(fails, fmt.Sprintf("%s's rtpengine runs %q, want %q", r.Pod.Name, r.Argv[1:], want))
		}
	}
	return g1.NewObservation("m03-config", fails, nil)
}

// SharedSockets judges m03-disjoint: in no scan does a socket of one
// relay belong to the other or sit on its ports, m03-listeners: each
// RTPengine listens only on its backend and its media ports, and
// m03-relay-listeners: each voip-relay only on its gate and ready.sock.
func SharedSockets(s Shared) []g1.Observation {
	var shared, listens, relayListens []string
	for _, name := range m03Scans {
		for i, r := range s.Relays {
			other := s.Relays[1-i]
			backend := fmt.Sprintf("127.0.0.1:%d", r.Block.RelayBackend.Port)
			for _, k := range r.held(s.Scans[name], "rtpengine") {
				named := k.Netid == "tcp" && k.Local == backend || r.inMedia(k)
				if k.listens() && !named {
					listens = append(listens, fmt.Sprintf("scan %s: %s's rtpengine listens on %s %s", name, r.Pod.Name, k.Netid, k.Local))
				}
			}
			gate := fmt.Sprintf("%s:%d", r.Block.GateIngress.BindIP, r.Block.GateIngress.Port)
			for _, k := range r.held(s.Scans[name], "voip-relay") {
				named := k.Netid == "udp" && k.Local == gate || k.Netid == "u_str" && k.Local == relay.ReadySocket
				if k.listens() && !named {
					relayListens = append(relayListens, fmt.Sprintf("scan %s: %s's voip-relay listens on %s %s", name, r.Pod.Name, k.Netid, k.Local))
				}
			}
			for _, k := range r.held(s.Scans[name], "") {
				if other.holds(k, "") || other.onPorts(k) {
					shared = append(shared, fmt.Sprintf("scan %s: %s's socket %s %s to %s is %s's too", name, r.Pod.Name, k.Netid, k.Local, k.Peer, other.Pod.Name))
				}
			}
		}
	}
	return []g1.Observation{g1.NewObservation("m03-disjoint", shared, nil), g1.NewObservation("m03-listeners", listens, nil),
		g1.NewObservation("m03-relay-listeners", relayListens, nil)}
}

// M03 judges the run of M03 that its driver left in dir.
func M03(dir string) ([]g1.Observation, error) {
	s, err := readShared(dir)
	if err != nil {
		return nil, err
	}
	place, owners := SharedPlacement(s), SharedOwners(s)
	if owners.Result == "fail" {
		// A relay without a block of its own need not become Ready, so the
		// placement does not decide the run alone.
		place.Kind = "m03-placement"
	}
	return append([]g1.Observation{place, SharedScans(s), SharedConfig(s), owners}, SharedSockets(s)...), nil
}

// readShared reads the run of M03 in dir.
func readShared(dir string) (Shared, error) {
	var epochs v1alpha1.RelayEpochList
	var eos v1alpha1.EndpointOwnershipList
	if err := ReadJSON(dir, "relayepochs.json", &epochs); err != nil {
		return Shared{}, err
	}
	if err := ReadJSON(dir, "endpointownerships.json", &eos); err != nil {
		return Shared{}, err
	}
	var offers map[string]struct{ OfferID, Unsent string }
	oerr := ReadJSON(dir, "offers.json", &offers)
	s := Shared{Scans: map[string]Scan{}}
	for i, name := range []string{"relay-1", "relay-2"} {
		r := &s.Relays[i]
		if err := ReadJSON(dir, name+".json", &r.Pod); err != nil {
			return s, err
		}
		if err := ReadJSON(dir, "claim-"+name+".json", &r.Claim); err != nil {
			return s, err
		}
		for _, re := range epochs.Items {
			if re.Spec.ClaimUID != string(r.Claim.UID) {
				continue
			}
			for _, eo := range eos.Items {
				if j := slices.IndexFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == re.Spec.Block }); j >= 0 {
					r.Block, r.LocalIP = eo.Spec.Blocks[j], eo.Spec.LocalIP
				}
			}
		}
		for i, when := range []string{"before", "after"} {
			ps := []*[]Process{&r.Before, &r.After}[i]
			file := "procs-" + name + "-" + when + ".txt"
			b, err := os.ReadFile(filepath.Join(dir, file))
			if err == nil && !listingEnd.Match(b) {
				err = errors.New(file + " does not end with an exit status of 0")
			}
			if err == nil {
				*ps, _, err = readSamples(filepath.Join(dir, file))
			}
			if err != nil {
				r.Unlisted = append(r.Unlisted, err.Error())
			}
		}
		b, err := os.ReadFile(filepath.Join(dir, "cmdline-"+name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return s, err
		}
		// The driver writes end after the argv, whose strings end with NUL.
		if argv, whole := strings.CutSuffix(string(b), "\x00end\n"); whole {
			r.Argv = strings.Split(argv, "\x00")
		}
		if oerr != nil {
			r.Unknown = oerr.Error()
			continue
		}
		r.Unknown, r.Refused = offered(filepath.Join(dir, "ng-"+name+".journal"), offers[name].OfferID, offers[name].Unsent)
		if r.Refused == "" {
			continue
		}
		// The journal has nothing of an offer that the gate refused.
		var unread string
		replies, _, err := readReplies(filepath.Join(dir, "ngsend-offer-"+name+".jsonl"), &unread)
		if err != nil {
			unread = err.Error()
		}
		switch reply := replies["offer"]; {
		case reply != nil:
			r.Refused += fmt.Sprintf("; the reply was %q", reply)
		case unread != "":
			r.Refused += "; the reply was not read: " + unread
		default:
			r.Refused += "; no reply came"
		}
	}
	for _, name := range m03Scans {
		b, err := os.ReadFile(filepath.Join(dir, "sockets-"+name+".txt"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return s, err
		}
		var sc Scan
		text, rc, _ := strings.Cut("\n"+string(b), "\n# rc ")
		if _, err := fmt.Sscan(rc, &sc.RC); err != nil {
			sc.Cut = "no exit status of ss"
		}
		if sc.Sockets, err = parseSockets(text); err != nil {
			sc.Cut = err.Error()
		}
		s.Scans[name] = sc
	}
	return s, nil
}

// offered returns why nothing shows whether the gate replied ok to request
// id, unsent when the driver could not send it, or that the journal at
// file has no such reply.
func offered(file, id, unsent string) (unknown, refused string) {
	if unsent != "" {
		return "not sent: " + unsent, ""
	}
	recs, why := wholeJournal(file)
	if why != "" {
		return why, ""
	}
	if !slices.ContainsFunc(recs, func(r journal.Record) bool { return r.Kind == journal.Reply && r.ID == id && r.Result == "ok" }) {
		return "", fmt.Sprintf("sent, but the journal has no ok reply to %s", id)
	}
	return "", ""
}
