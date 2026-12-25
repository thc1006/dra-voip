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
	"cmp"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// quietWindow is internal/node's QuietWindow, which builds only on Linux.
const quietWindow = 10 * time.Second

// q02Cut is how long ua-b must stay cut off once relay-1's Pod is gone.
const q02Cut = quietWindow + time.Minute

// Q02 judges a call whose callee ua-b got no BYE and went on sending,
// with its media dropped on the lab bridge, while relay-1 was deleted.
// q02-block-end fails as blockEnd says, and holds when dra-voip-node only
// quarantined relay-1's block, at its cleaning deadline. It is void as
// blockEnd says, when a drop took no packet, was
// not observed, or ended before the block's end or before q02Cut was over,
// as when the log was read before that, and when ua-b did not send RTP
// and RTCP from the delete until the block's end. A file that cannot be
// read is a void too, so that it does not hide a failure.
func Q02(dir string) ([]g1.Observation, error) {
	at, unmarked := marks(filepath.Join(dir, "marks.tsv"))
	fails, voids, end, err := blockEnd(dir, at, "CleaningDeadline")
	if err != nil {
		return nil, err
	}
	if unmarked != nil {
		voids = append(voids, unmarked.Error())
	}
	until := at["gone"].Add(q02Cut)
	if at["read"].Before(until) {
		voids = append(voids, fmt.Sprintf("the node's log was read at %s, before %s", at["read"], until))
	}
	// Media that got through before the block's end may have caused it.
	if end.After(until) {
		until = end
	}
	cut, err := cutUntil(filepath.Join(dir, "cut", "injections", "faults.json"), until, "bye-to-ua-b", "bye-from-ua-b", "media-ua-b")
	if err != nil {
		voids = append(voids, err.Error())
	}
	sent, err := sentBetween(filepath.Join(dir, "call"), "ua-b", at["deleted"], end)
	if err != nil {
		voids = append(voids, err.Error())
	}
	return []g1.Observation{g1.NewObservation("q02-block-end", fails, slices.Concat(voids, cut, sent))}, nil
}

// cutUntil says which of the drops ids in the g0run faults records of
// file took no packet, were not observed, or ended before until.
func cutUntil(file string, until time.Time, ids ...string) ([]string, error) {
	var ins []runjson.Injection
	if err := readJSON(file, &ins); err != nil {
		return nil, err
	}
	find := func(id string) runjson.Injection {
		i := slices.IndexFunc(ins, func(in runjson.Injection) bool { return string(in.ID) == id && in.Observed })
		if i < 0 {
			return runjson.Injection{}
		}
		return ins[i]
	}
	var bad []string
	for _, id := range ids {
		on, off := find(id), find(id+"-off")
		switch {
		case on.NFTCounter == nil || on.NFTCounter.After <= on.NFTCounter.Before:
			bad = append(bad, id+" dropped no packet")
		case off.EMin == nil:
			bad = append(bad, id+"'s end was not observed")
		case off.EMin.Before(until):
			bad = append(bad, fmt.Sprintf("%s ended at %s, before %s", id, off.EMin, until))
		}
	}
	return bad, nil
}

// sentBetween says when lab UA ua, by the capture of its VM's tap in run
// directory call, did not send both RTP and RTCP from from until to, by
// the first and the last packet of each. It does not see a pause.
func sentBetween(call, ua string, from, to time.Time) ([]string, error) {
	u, err := topology.G0b().UA(ua)
	if err != nil {
		return nil, err
	}
	vm, err := lab.G0b().HostOf(ua)
	if err != nil {
		return nil, err
	}
	udps, _, err := capture.ReadUDP(filepath.Join(call, "capture", "tap-"+lab.MediaTap(vm.Name)+".pcap"))
	if err != nil {
		return nil, err
	}
	var bad []string
	for _, s := range []struct {
		what string
		port uint16
	}{{"RTP", u.RTPPort}, {"RTCP", u.RTPPort + 1}} {
		src := netip.AddrPortFrom(u.IP, s.port)
		of := slices.DeleteFunc(slices.Clone(udps), func(p capture.UDP) bool { return p.Src != src })
		slices.SortFunc(of, func(a, b capture.UDP) int { return cmp.Compare(a.At.UnixNano(), b.At.UnixNano()) })
		if len(of) == 0 || of[0].At.After(from) || of[len(of)-1].At.Before(to) {
			bad = append(bad, fmt.Sprintf("%s did not send %s from %s until %s", ua, s.what, from, to))
		}
	}
	return bad, nil
}
