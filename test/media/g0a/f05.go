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
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// F05 injection IDs and when the injection starts after the connect: past
// pjsua's SRTP probation of 100 packets (transport_srtp.c L128 to L132),
// in which it may take a replay for a restart.
const (
	ReplayID   = "replay"
	WrongKeyID = "wrong-key"
	F05After   = 5 * time.Second
)

// F05Kinds are the kinds of what F05's variants inject.
var F05Kinds = map[string]runjson.InjectionKind{ReplayID: "replayed-srtp", WrongKeyID: "wrong-key-srtp"}

// onlySuite has relay-1 offer the callee only the profile's crypto suite.
const onlySuite = "SDES-only-AES_CM_128_HMAC_SHA1_80"

// replayFrom and replayCount pick caller packets past the SRTP probation.
const replayFrom, replayCount = 150, 50

// runF05 runs call c with SRTP on both legs and RTPengine recrypting it,
// and F05After after the connect injects the caller's SRTP again
// (variant replay) or SRTP under a wrong key (wrong-key) towards relay-1,
// from the caller's address, for 1 s. At InjectAfter, when that is over, it
// queries relay-1 for its error counts.
func runF05(ctx context.Context, d deps, dir, runID string, c Call, bin, variant string) (Session, error) {
	if F05Kinds[variant] == "" {
		return Session{}, fmt.Errorf("g0a does not run item F05, variant %q", variant)
	}
	t := topology.G0a()
	calleeArgs, _ := CalleeArgs(t, c)
	callerArgs, _ := CallerArgs(t, c)
	d.extra, d.nft = 1, true
	d.variant = kamailiocfg.Variant{OfferFlags: []string{kamailiocfg.Recrypt, onlySuite}}
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		return r.call(ctx, c, slices.Concat(SRTPArgs, callerArgs), slices.Concat(SRTPArgs, calleeArgs), func(ctx context.Context) error {
			at, err := r.connect(ctx, c)
			if err != nil {
				return err
			}
			r.until(at.Add(F05After))
			if err := r.srtpInject(ctx, c, bin, variant); err != nil {
				return err
			}
			r.until(at.Add(InjectAfter))
			return r.query(ctx, c)
		})
	})
}

// srtpInject sends what F05 variant injects.
func (r *runner) srtpInject(ctx context.Context, c Call, bin, variant string) error {
	args, err := SRTPInjectArgs(ctx, filepath.Join(r.dir, "capture/bridge.pcap"), "/capture/bridge.pcap", r.t, c, variant, r.captureEnded)
	return r.injector(ctx, bin, variant, F05Kinds[variant], []string{"NET_RAW"}, err, args...)
}

// SRTPInjectArgs are the injector's arguments for F05 variant in call c on
// t, along the caller's last RTP to a relay in pcap, a capture that ends
// when ended closes and that the injector reads at path at.
func SRTPInjectArgs(ctx context.Context, pcap, at string, t topology.Topology, c Call, variant string, ended <-chan struct{}) ([]string, error) {
	caller, err := t.UA(c.Caller)
	if err != nil {
		return nil, err
	}
	from := netip.AddrPortFrom(caller.IP, caller.RTPPort)
	var to netip.AddrPort
	var h rtp.Header
	err = follow(ctx, pcap, ended, 5*time.Second, func(udps []capture.UDP) bool {
		for _, u := range udps {
			if hh, _, err := rtp.Parse(u.Payload); err == nil && u.Src == from && slices.ContainsFunc(t.Relays, func(r topology.Relay) bool { return r.InMedia(u.Dst) }) {
				to, h = u.Dst, hh
			}
		}
		return to.IsValid()
	})
	if err != nil {
		return nil, fmt.Errorf("no RTP from %s to a relay: %w", from, err)
	}
	if variant == ReplayID {
		return []string{"replay", "-pcap", at, "-from", from.String(), "-to", to.String(),
			"-first", fmt.Sprint(replayFrom), "-count", fmt.Sprint(replayCount)}, nil
	}
	return []string{"forge", "-wrong-key", "-from", from.String(), "-to", to.String(),
		"-ssrc", fmt.Sprint(h.SSRC), "-seq", fmt.Sprint(h.Seq), "-ts", fmt.Sprint(h.Timestamp),
		"-duration", "1s", "-freq", fmt.Sprint(tone.Frequencies[caller.Tone])}, nil
}
