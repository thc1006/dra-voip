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
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Route judges x04-route from the gate journals and guard records in
// dir: each relay that claims.json names by its call journaled that call,
// whose Call-ID is in ua/CALL-caller/steps.jsonl, and no other, and the
// guard of each call placed held. An offer that a gate refused is not in
// its journal; kamailioOffers judges what Kamailio sent. A file that
// cannot be read or parsed voids it, but a caller with no steps.jsonl
// placed no call; only claims.json is needed to judge at all.
func Route(dir string) (g1.Observation, error) {
	var claims map[string]string
	if err := g2.ReadJSON(dir, "claims.json", &claims); err != nil {
		return g1.Observation{}, err
	}
	var fails, voids, timedOut []string
	calls := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(claims)) {
		call, err := callID(dir, name)
		if err != nil {
			voids = append(voids, fmt.Sprintf("call %s: %v", name, err))
			continue
		}
		if call != "" {
			calls[name] = call
		}
		// A guard file that cannot be read has no result.
		g, _ := os.ReadFile(filepath.Join(dir, "guard-"+name+".txt"))
		lines := strings.Split(strings.TrimSpace(string(g)), "\n")
		switch last := lines[len(lines)-1]; {
		case call == "" || last == "held":
		case last == "timeout":
			timedOut = append(timedOut, name)
		default:
			voids = append(voids, fmt.Sprintf("no guard result of call %s", name))
		}
		records, err := journal.Records(filepath.Join(dir, "journal-worker-a-"+claims[name]+".ng.journal"))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			voids = append(voids, fmt.Sprintf("no journal of relay %s", name))
			continue
		case err != nil:
			voids = append(voids, fmt.Sprintf("relay %s: %v", name, err))
			continue
		}
		f, v := ownCall(records, call)
		for _, r := range f {
			fails = append(fails, "relay "+name+": "+r)
		}
		for _, r := range v {
			voids = append(voids, "relay "+name+": "+r)
		}
	}
	f, v := guardTimeouts(dir, timedOut)
	fails, voids = append(fails, f...), append(voids, v...)
	f, v = kamailioOffers(dir, claims, calls)
	return g1.NewObservation("x04-route", append(fails, f...), append(voids, v...)), nil
}

// kamailioOffers judges what Kamailio sent each gate for each call of
// calls, a Call-ID by name, in the bridge capture: every request goes to
// the gate of the block of the call's relay, whose claim claims names,
// and carries that relay's Claim UID and epoch. A call without an offer
// at that gate voids, as the capture may have missed it, and so does a
// capture with holes.
func kamailioOffers(dir string, claims, calls map[string]string) (fails, voids []string) {
	var eos v1alpha1.EndpointOwnershipList
	err := g2.ReadJSON(dir, "endpointownerships.json", &eos)
	var epochs []v1alpha1.RelayEpoch
	if err == nil {
		epochs, err = g1.Watched[v1alpha1.RelayEpoch](filepath.Join(dir, "watch-relayepochs.json"))
	}
	var udps []capture.UDP
	var st capture.Stats
	if err == nil {
		udps, st, err = capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	}
	if err != nil {
		return nil, []string{fmt.Sprintf("Kamailio's requests are not judged: %v", g0a.MaskText(dir, err.Error()))}
	}
	_, voids = captureHoles(dir, "bridge", st)
	gates := map[string]netip.AddrPort{}
	for _, eo := range eos.Items {
		for _, b := range eo.Spec.Blocks {
			gate, err := netip.ParseAddrPort(fmt.Sprintf("%s:%d", b.GateIngress.BindIP, b.GateIngress.Port))
			if err != nil {
				return nil, []string{fmt.Sprintf("Kamailio's requests are not judged: block %s: %v", b.Name, err)}
			}
			gates[b.Name] = gate
		}
	}
	for _, name := range slices.Sorted(maps.Keys(calls)) {
		i := slices.IndexFunc(epochs, func(re v1alpha1.RelayEpoch) bool { return re.Spec.ClaimUID == claims[name] })
		if i < 0 {
			voids = append(voids, fmt.Sprintf("relay %s has no RelayEpoch", name))
			continue
		}
		re, offered := epochs[i].Spec, false
		for _, block := range slices.Sorted(maps.Keys(gates)) {
			reqs, err := g2.KamailioRequests(udps, topology.G0b().Kamailio.IP, gates[block], calls[name])
			if err != nil {
				voids = append(voids, fmt.Sprintf("call %s at block %s: %v", name, block, err))
			}
			for _, r := range reqs {
				cmd, claim, epoch := r.Value["command"], r.Value["dra-claim-uid"], r.Value["dra-relay-epoch"]
				switch {
				case block != re.Block:
					fails = append(fails, fmt.Sprintf("Kamailio sent call %s's %v to block %s, not to relay %s's", name, cmd, block, name))
				case claim != re.ClaimUID || epoch != re.Epoch:
					fails = append(fails, fmt.Sprintf("call %s's %v names claim %v and epoch %v, not relay %s's", name, cmd, claim, epoch, name))
				case cmd == "offer":
					offered = true
				}
			}
		}
		if !offered {
			voids = append(voids, fmt.Sprintf("the bridge capture has no offer of call %s to relay %s's gate", name, name))
		}
	}
	return fails, voids
}

// captureHoles says why labcap's capture name in dir, read with st, may
// have missed a datagram: one cut short or lost, labcap's exit other
// than 0, or a tcpdump that, as capture/NAME.json records, exited other
// than 0, was not signaled, or had kernel drops that are not 0 or
// unknown. It returns the capture's record too.
func captureHoles(dir, name string, st capture.Stats) (g0a.CaptureRecord, []string) {
	var why []string
	if st.Truncated != 0 || st.FragmentsDropped != 0 || st.IncompleteTail {
		why = append(why, fmt.Sprintf("the %s capture has %d datagrams cut short and %d fragments dropped, and an incomplete tail: %t",
			name, st.Truncated, st.FragmentsDropped, st.IncompleteTail))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "labcap.exit")); err != nil || strings.TrimSpace(string(b)) != "0" {
		why = append(why, fmt.Sprintf("labcap's exit status is %q, not 0", strings.TrimSpace(string(b))))
	}
	var cr g0a.CaptureRecord
	if err := g2.ReadJSON(filepath.Join(dir, "capture"), name+".json", &cr); err != nil {
		return cr, append(why, fmt.Sprintf("the %s capture's record: %v", name, g0a.MaskText(dir, err.Error())))
	}
	if s := cr.Stop; s.ExitCode != 0 || !s.Signaled || !s.DropsKnown || s.KernelDrops != 0 {
		why = append(why, fmt.Sprintf("the %s capture's tcpdump exited %d, signaled %t, with kernel drops %d, known %t",
			name, s.ExitCode, s.Signaled, s.KernelDrops, s.DropsKnown))
	}
	return cr, why
}

// guardRows are the rows in which the driver waits for each call's guard.
var guardRows = map[string]string{"a": "2", "b": "6", "c": "19"}

// guardTimeouts judges the guards of calls that timed out: a fail, or a
// void when the driver stalled in the guard's row, as then the cap says
// nothing of the product. The driver's heartbeat is the only evidence of
// a stall read; without it, or without the times of the row and of the
// step after it, each is void.
func guardTimeouts(dir string, calls []string) (fails, voids []string) {
	if len(calls) == 0 {
		return nil, nil
	}
	steps, at, errSteps := stepTimes(dir)
	var stalls []lab.Window
	err := errSteps
	if len(at) > 0 {
		stalls, err = Stalls(filepath.Join(dir, "heartbeat.txt"), at[len(at)-1])
	}
	// The run's directory is no part of the reason.
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = fmt.Errorf("%s: %w", filepath.Base(pe.Path), pe.Err)
	}
	for _, c := range calls {
		i := slices.Index(steps, "row "+guardRows[c])
		switch {
		case err != nil:
			voids = append(voids, fmt.Sprintf("the timeout of call %s's guard is not judged: %v", c, err))
			continue
		case i < 0:
			voids = append(voids, fmt.Sprintf("steps.txt has no row %s, the guard of call %s", guardRows[c], c))
			continue
		case errSteps != nil && i == len(at)-1:
			voids = append(voids, fmt.Sprintf("the end of row %s, the guard of call %s, is not known: %v", guardRows[c], c, errSteps))
			continue
		}
		from, to := at[i], at[min(i+1, len(at)-1)]
		if slices.ContainsFunc(stalls, func(w lab.Window) bool { return w.From.Before(to) && w.To.After(from) }) {
			voids = append(voids, fmt.Sprintf("the guard of call %s timed out while the driver stalled", c))
			continue
		}
		fails = append(fails, fmt.Sprintf("the guard of call %s did not hold within the cap", c))
	}
	return fails, voids
}

// stepTimes returns the steps of dir's steps.txt, a line "TIME STEP"
// each, and their times. With an error, which names the first line that
// is broken or cut short, come those of the others.
func stepTimes(dir string) (steps []string, at []time.Time, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "steps.txt"))
	if err != nil {
		return nil, nil, err
	}
	for l := range strings.Lines(string(b)) {
		t, step, _ := strings.Cut(strings.TrimSpace(l), " ")
		ts, bad := time.Parse(time.RFC3339Nano, t)
		if bad == nil && !strings.HasSuffix(l, "\n") {
			bad = fmt.Errorf("%q has no newline", l)
		}
		if bad != nil {
			err = cmp.Or(err, fmt.Errorf("steps.txt: %w", bad))
			continue
		}
		steps, at = append(steps, step), append(at, ts)
	}
	if len(at) == 0 {
		err = cmp.Or(err, errors.New("steps.txt is empty"))
	}
	return steps, at, err
}

// callID returns the Call-ID of call name's INVITE, or "" when name
// placed no call.
func callID(dir, name string) (string, error) {
	f, err := os.Open(filepath.Join(dir, "ua", name+"-caller", "steps.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }() // read-only
	for d := json.NewDecoder(f); d.More(); {
		var s struct{ ID, CallID string }
		if err := d.Decode(&s); err != nil {
			return "", fmt.Errorf("steps.jsonl: %w", err)
		}
		if s.ID == "invite" {
			return s.CallID, nil
		}
	}
	return "", nil
}
