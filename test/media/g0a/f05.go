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
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// F05 injection IDs and when the injection starts after the connect: past
// pjsua's SRTP probation of 100 packets (transport_srtp.c L128 to L132),
// in which it may take a replay for a restart.
const (
	replayID   = "replay"
	wrongKeyID = "wrong-key"
	f05After   = 5 * time.Second
)

// onlySuite has relay-1 offer the callee only the profile's crypto suite.
const onlySuite = "SDES-only-AES_CM_128_HMAC_SHA1_80"

// replayFrom and replayCount pick caller packets past the SRTP probation.
const replayFrom, replayCount = 150, 50

// runF05 runs call c with SRTP on both legs and RTPengine recrypting it,
// and f05After after the connect injects the caller's SRTP again
// (variant replay) or SRTP under a wrong key (wrong-key) towards relay-1,
// from the caller's address, for 1 s.
func runF05(ctx context.Context, d deps, dir, runID string, c Call, bin, variant string) (Session, error) {
	if variant != replayID && variant != wrongKeyID {
		return Session{}, fmt.Errorf("g0a does not run item F05, variant %q", variant)
	}
	t := topology.G0a()
	calleeArgs, _ := CalleeArgs(t, c)
	callerArgs, _ := CallerArgs(t, c)
	d.extra, d.nft = 1, true
	d.variant = kamailiocfg.Variant{OfferFlags: []string{kamailiocfg.Recrypt, onlySuite}}
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		return r.call(ctx, c, slices.Concat(srtpArgs, callerArgs), slices.Concat(srtpArgs, calleeArgs), func(ctx context.Context) error {
			at, err := r.connect(ctx, c)
			if err != nil {
				return err
			}
			r.until(at.Add(f05After))
			return r.srtpInject(ctx, c, bin, variant)
		})
	})
}

// srtpInject sends what F05 variant injects, along the caller's last
// RTP to relay-1 in the capture.
func (r *runner) srtpInject(ctx context.Context, c Call, bin, variant string) error {
	caller, _ := r.t.UA(c.Caller)
	from := netip.AddrPortFrom(caller.IP, caller.RTPPort)
	var to netip.AddrPort
	var h rtp.Header
	err := follow(ctx, filepath.Join(r.dir, "capture/bridge.pcap"), r.captureEnded, 5*time.Second, func(udps []capture.UDP) bool {
		for _, u := range udps {
			if hh, _, err := rtp.Parse(u.Payload); err == nil && u.Src == from && u.Dst.Addr() == r.t.Relays[0].IP {
				to, h = u.Dst, hh
			}
		}
		return to.IsValid()
	})
	if err != nil {
		err = fmt.Errorf("no RTP from %s to %s: %w", from, r.t.Relays[0].IP, err)
	}
	if variant == replayID {
		return r.injector(ctx, bin, replayID, "forged-rtp", []string{"NET_RAW"}, err, "replay",
			"-pcap", "/capture/bridge.pcap", "-from", from.String(), "-to", to.String(),
			"-first", fmt.Sprint(replayFrom), "-count", fmt.Sprint(replayCount))
	}
	return r.injector(ctx, bin, wrongKeyID, "forged-rtp", []string{"NET_RAW"}, err, "forge", "-wrong-key",
		"-from", from.String(), "-to", to.String(),
		"-ssrc", fmt.Sprint(h.SSRC), "-seq", fmt.Sprint(h.Seq), "-ts", fmt.Sprint(h.Timestamp),
		"-duration", "1s", "-freq", fmt.Sprint(tone.Frequencies[caller.Tone]))
}
