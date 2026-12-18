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
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// RelayLog returns an error unless logs, RTPengine's log of each relay by
// name, show that relay pick alone carried call callID: pick's log, if
// there is one, has the call's "Creating new call" line and a "Confirmed
// peer address as" line of the call for each of peers, and no other log
// has a line of the call. With pick "", two logs with one are an error.
func RelayLog(logs map[string]string, pick, callID string, peers []netip.AddrPort) error {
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
		if name != pick && len(callLines(logs[name], callID)) > 0 {
			named = append(named, fmt.Errorf("the log of %s names call %s", name, callID))
		}
	}
	if pick != "" || len(named) > 1 {
		errs = append(errs, named...)
	}
	return errors.Join(errs...)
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

// judgeRelayLog judges j by RelayLog on the logs of t's relays in the path
// run in dir, with the RTP and RTCP ports of PathCall's UAs as peers, and
// returns the logs it copied to call/g2. Unless RelayLog fails, unseen,
// why pick is not known, or a relay without a log voids j.
func judgeRelayLog(j *runjson.Judgment, dir, call string, t topology.Topology, pick, callID string, unseen error) ([]runjson.File, error) {
	var peers []netip.AddrPort
	for _, name := range []string{PathCall.Caller, PathCall.Callee} {
		ua, err := t.UA(name)
		if err != nil && pick != "" {
			return nil, err
		}
		peers = append(peers, netip.AddrPortFrom(ua.IP, ua.RTPPort), netip.AddrPortFrom(ua.IP, ua.RTPPort+1))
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
			f, err = keep(call, p, b)
		}
		if err != nil {
			return nil, err
		}
		files, logs[r.Name] = append(files, f), string(b)
		j.Evidence = append(j.Evidence, f.ID)
	}
	var err error
	// Without a Call-ID every "[]" or "[/" line would be the call's.
	if callID != "" {
		err = RelayLog(logs, pick, callID, peers)
	}
	switch {
	case err != nil:
		j.Result, j.Reasons = "fail", []runjson.Reason{reason("content/path-relay-log", err)}
	case unseen != nil:
		j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-relay-log", unseen)}
	case len(missing) > 0:
		j.Result, j.Reasons = "void", []runjson.Reason{runjson.Reason("observation-requirement/path-relay-log: no log of " + strings.Join(missing, ", "))}
	}
	return files, nil
}
