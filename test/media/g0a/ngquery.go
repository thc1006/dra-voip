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

package g0a

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// QueryFile holds relay-1's reply to self-test 5's query, as ngquery wrote it.
const QueryFile = "ng/query.bencode"

// queryAfter is when self-test 5 queries relay-1 after the connect.
const queryAfter = 5 * time.Second

// runForceTranscoding runs call c as RunM01 does, with force-transcoding in
// Kamailio's offer flags, and queries relay-1 for the call with ngquery,
// at host path bin, 5 s after the connect (self-test 5).
func runForceTranscoding(ctx context.Context, d deps, dir, runID string, c Call, bin string) (Session, error) {
	t := topology.G0a()
	calleeArgs, _ := CalleeArgs(t, c)
	callerArgs, _ := CallerArgs(t, c)
	d.variant = kamailiocfg.Variant{OfferFlags: []string{kamailiocfg.ForceTranscoding}}
	d.extra, d.nft = 1, true
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		return r.call(ctx, c, callerArgs, calleeArgs, func(ctx context.Context) error {
			at, err := r.connect(ctx, c)
			if err != nil {
				return err
			}
			r.until(at.Add(queryAfter))
			return r.query(ctx, c, bin)
		})
	})
}

// callerInvite returns c's caller's first INVITE in the capture so far.
func (r *runner) callerInvite(ctx context.Context, c Call) (*sipPacket, error) {
	caller, _ := r.t.UA(c.Caller)
	callerSIP, kamSIP := netip.AddrPortFrom(caller.IP, r.t.SIPPort), netip.AddrPortFrom(r.t.Kamailio.IP, r.t.SIPPort)
	var inv *sipPacket
	err := follow(ctx, filepath.Join(r.dir, "capture/bridge.pcap"), r.captureEnded, 5*time.Second, func(udps []capture.UDP) bool {
		inv = callerInvite(udps, callerSIP, kamSIP)
		return inv != nil
	})
	if err != nil {
		return nil, fmt.Errorf("no INVITE from %s: %w", callerSIP, err)
	}
	return inv, nil
}

// query asks relay-1 about c in a container of the nft-helper image in
// relay-1's netns. A query that fails is a problem of the run, which goes
// on for its evidence.
func (r *runner) query(ctx context.Context, c Call, bin string) error {
	sum, _, err := hashFile(bin)
	if err != nil {
		return r.step("hash ngquery", err)
	}
	r.logf("ngquery %s, sha256 %s", bin, sum)
	inv, err := r.callerInvite(ctx, c)
	if err != nil {
		r.problem(fmt.Sprintf("no Call-ID for the query: %v", err))
		return nil
	}
	id := inv.m.CallID
	relay := r.t.Relays[0]
	s := containers.Spec{Name: containerName(r.t, "ngquery"), Image: NftHelperImage, Labels: r.labels,
		NetnsOf: containerName(r.t, relay.Name), Mounts: []containers.Mount{{Host: bin, Container: "/usr/local/bin/ngquery", ReadOnly: true}},
		Args: []string{"ngquery", "-ng", netip.AddrPortFrom(relay.IP, relay.NGPort).String(), "-call-id", id}}
	if err := r.room(); err != nil {
		return r.step("query "+relay.Name, err)
	}
	r.containers = append(r.containers, s.Name)
	r.live++
	sent := r.d.now()
	out, err := r.rt.RunOnce(ctx, r.byID(s))
	r.live--
	r.logf("query %s for %s: sent after %s, %d bytes back by %s", relay.Name, id, utc(sent).Format(time.RFC3339Nano),
		len(out), utc(r.d.now()).Format(time.RFC3339Nano))
	if err != nil {
		r.problem(fmt.Sprintf("query %s: %v", relay.Name, err))
		return nil
	}
	if err := os.MkdirAll(filepath.Join(r.dir, filepath.Dir(QueryFile)), 0o755); err != nil {
		return r.step("write "+QueryFile, err)
	}
	return r.step("write "+QueryFile, os.WriteFile(filepath.Join(r.dir, QueryFile), out, 0o644))
}
