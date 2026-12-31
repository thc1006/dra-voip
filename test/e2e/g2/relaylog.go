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
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// RelayLog returns an error unless logs, RTPengine's log of each relay by
// name, show that relay pick alone carried call callID: pick's log, if
// there is one, has the call's "Creating new call" line and a "Confirmed
// peer address as" line of the call for each of peers, and no other log
// has a line of the call but those of tried, whose journals show a
// TombstonedTry. With pick "", two logs with one are an error.
func RelayLog(logs map[string]string, pick, callID string, peers []netip.AddrPort, tried map[string]bool) error {
	var errs []error
	if log, ok := logs[pick]; ok {
		lines := callLines(log, callID)
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasSuffix(l, "Creating new call") }) {
			errs = append(errs, fmt.Errorf("the log of %s has no new call %s", pick, callID))
		}
		for _, p := range peers {
			if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasSuffix(l, "Confirmed peer address as "+p.String()) }) {
				errs = append(errs, fmt.Errorf("the log of %s confirms no peer %s of call %s", pick, p, callID))
			}
		}
	}
	var named []error
	for _, name := range slices.Sorted(maps.Keys(logs)) {
		if name != pick && !tried[name] && len(callLines(logs[name], callID)) > 0 {
			named = append(named, fmt.Errorf("the log of %s names call %s", name, callID))
		}
	}
	if pick != "" || len(named) > 1 {
		errs = append(errs, named...)
	}
	return errors.Join(errs...)
}

// TombstonedTry reports whether records, a relay's gate journal, show
// that call callID's first request, its initial offer, had an unknown
// outcome and then its tombstone, and that a tombstone of the call was
// cleared after that, with no query finding the call gone before: the
// accepted delete. Kamailio then tried the next set, and the relay kept
// no share of the call. offered anchors on the same request. open reports
// whether records that ended early may lack the rest of such a try: they show
// no reply to the offer first, no gone and no answer as first request.
func TombstonedTry(records []journal.Record, callID string) (tried, open bool) {
	i := slices.IndexFunc(records, func(r journal.Record) bool { return r.Kind == journal.Request && r.CallID == callID })
	if i < 0 || records[i].ToTag != "" {
		return false, i < 0
	}
	answered := false
	offer, want := records[i].ID, []journal.Kind{journal.Unknown, journal.TombstoneSet}
	for _, r := range records[i+1:] {
		switch {
		case r.CallID != callID:
		case len(want) > 0 && r.ID == offer && r.Kind == want[0]:
			want = want[1:]
		case r.Kind == journal.Gone:
			return false, false
		case len(want) == 0 && r.Kind == journal.TombstoneClear:
			return true, false
		case len(want) == 2 && r.ID == offer && r.Kind == journal.Reply:
			answered = true
		}
	}
	return false, !answered
}

// callLines are the lines of log that RTPengine wrote for call callID:
// they start with its ID, alone or with a branch.
func callLines(log, callID string) []string {
	var lines []string
	for l := range strings.Lines(log) {
		if strings.Contains(l, "["+callID+"]") || strings.Contains(l, "["+callID+"/") {
			lines = append(lines, strings.TrimSpace(l))
		}
	}
	return lines
}

// uaPeers returns where ua sends its RTP from and, with rtcp, its RTCP.
func uaPeers(ua topology.UA, rtcp bool) []netip.AddrPort {
	peers := []netip.AddrPort{netip.AddrPortFrom(ua.IP, ua.RTPPort)}
	if rtcp {
		peers = append(peers, netip.AddrPortFrom(ua.IP, ua.RTPPort+1))
	}
	return peers
}

// callerPeers returns the addresses at which relay pick gets the RTP and,
// with rtcp, RTCP of caller: its own, or its NAT's if the formal run in call has a
// capture inside one, which then joins j's evidence. Its error names those
// that capture shows no flow of.
func callerPeers(j *runjson.Judgment, call string, t topology.Topology, caller topology.UA, pick string, rtcp bool) ([]netip.AddrPort, error) {
	own := uaPeers(caller, rtcp)
	seen, err := g0a.ReadNATCall(call, t, caller.Name)
	if err != nil || !seen.Inner.IP.IsValid() {
		return own, err
	}
	j.Evidence = append(j.Evidence, g0a.NATInsideID)
	i := slices.IndexFunc(t.Relays, func(r topology.Relay) bool { return r.Name == pick })
	var peers []netip.AddrPort
	var errs []error
	for _, p := range own {
		inner := netip.AddrPortFrom(seen.Inner.IP, p.Port())
		k := slices.IndexFunc(seen.Flows, func(f nat.Flow) bool { return f.Inner == inner && f.Remote.Addr() == t.Relays[i].IP })
		if k < 0 {
			errs = append(errs, fmt.Errorf("the capture inside the NAT shows no flow of %s to %s", inner, pick))
			continue
		}
		peers = append(peers, seen.Flows[k].Outer)
	}
	return peers, errors.Join(errs...)
}

// judgeRelayLog judges j by RelayLog on the logs of t's relays in the path
// run of c in dir, with the RTP and, with rtcp, RTCP ports of c's UAs as peers,
// the caller's as its NAT maps them, and returns the logs it copied to call/g2.
// Another relay whose log names the call is tried if its journal,
// ng-RELAY.journal, shows a TombstonedTry; that journal joins the evidence.
// Unless RelayLog fails, unseen, why pick is not known, a relay without a
// whole log, or a journal cut before it shows such a try or none voids j.
// What pick's log lacks when it is not whole is no failure.
func judgeRelayLog(j *runjson.Judgment, dir, call string, c g0a.Call, t topology.Topology, pick, callID string, rtcp bool, unseen error) ([]runjson.File, error) {
	var peers []netip.AddrPort
	if pick != "" {
		caller, err1 := t.UA(c.Caller)
		callee, err2 := t.UA(c.Callee)
		if err := errors.Join(err1, err2); err != nil {
			return nil, err
		}
		peers, unseen = callerPeers(j, call, t, caller, pick, rtcp)
		peers = append(peers, uaPeers(callee, rtcp)...)
	}
	logs := map[string]string{}
	var files []runjson.File
	var missing []string
	for _, r := range t.Relays {
		// g2path.sh names a relay's log after its Pod, which has the relay's name.
		p := pathFile{"g2-" + r.Name + "-log", "component-log", "summary/relay-" + r.Name + ".log"}
		b, err := os.ReadFile(filepath.Join(dir, p.path))
		if errors.Is(err, fs.ErrNotExist) || err == nil && len(b) == 0 {
			missing = append(missing, r.Name)
			continue
		}
		var f runjson.File
		if err == nil {
			f, err = keep(call, p, bytes.NewReader(b))
		}
		if err != nil {
			return nil, err
		}
		files = append(files, f)
		j.Evidence = append(j.Evidence, f.ID)
		if g1.LogCut(b) != nil {
			missing = append(missing, r.Name)
			if r.Name == pick {
				continue
			}
		}
		logs[r.Name] = string(b)
	}
	var err, cut error
	// Without a Call-ID every "[]" or "[/" line would be the call's.
	if callID != "" {
		tried := map[string]bool{}
		for _, r := range t.Relays {
			if r.Name == pick || len(callLines(logs[r.Name], callID)) == 0 {
				continue
			}
			// The drained relay's journal is ng.journal; it is not tried.
			records, jerr := WholeJournal(filepath.Join(dir, "ng-"+r.Name+".journal"))
			done, open := TombstonedTry(records, callID)
			if open = open && !ReadToEnd(records, jerr) && !errors.Is(jerr, fs.ErrNotExist); open {
				cut = errors.Join(cut, jerr)
			}
			if done || open {
				tried[r.Name] = true
				j.Evidence = append(j.Evidence, runjson.ID("g2-"+r.Name+"-ng-journal"))
			}
		}
		err = RelayLog(logs, pick, callID, peers, tried)
	}
	if unseen != nil {
		j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-relay-log", unseen)}
	}
	if cut != nil {
		j.Result = "void"
		j.Reasons = append(j.Reasons, reason("observation-requirement/path-relay-log", cut))
	}
	if len(missing) > 0 {
		j.Result = "void"
		j.Reasons = append(j.Reasons, runjson.Reason("observation-requirement/path-relay-log: no whole log of "+strings.Join(missing, ", ")))
	}
	if err != nil {
		j.Result, j.Reasons = "fail", append([]runjson.Reason{reason("content/path-relay-log", err)}, j.Reasons...)
	}
	return files, nil
}
