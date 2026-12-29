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

package faults

import (
	"errors"
	"net/netip"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// CutUA are the steps of a run that cut ua of t off on the bridge of l
// from the start until off: the BYEs that Kamailio sends it, those that
// its VM sends Kamailio, which are its own only while no other UA there
// has a call, and with media the RTP and RTCP it sends from its ports. A
// BYE of any call of ua is dropped, so a run gives ua one call at a time.
func CutUA(t topology.Topology, l lab.Lab, ua string, media bool, off time.Duration) ([]Step, error) {
	u, uerr := t.UA(ua)
	vm, verr := l.HostOf(ua)
	cp, kerr := l.HostOf("kamailio")
	if err := errors.Join(uerr, verr, kerr); err != nil {
		return nil, err
	}
	to, terr := SIPMatch(lab.MediaTap(cp.Name), netip.AddrPortFrom(u.IP, t.SIPPort), "BYE ")
	from, ferr := SIPMatch(lab.MediaTap(vm.Name), netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort), "BYE ")
	rtp, merr := MediaMatch(lab.MediaTap(vm.Name), sipmsg.SDP{ConnAddr: u.IP, Audio: &sipmsg.Media{Port: u.RTPPort}})
	if err := errors.Join(terr, ferr, merr); err != nil {
		return nil, err
	}
	steps := []Step{{ID: "bye-to-" + ua, Kind: "sip-drop", Match: to, Off: off}, {ID: "bye-from-" + ua, Kind: "sip-drop", Match: from, Off: off}}
	if media {
		steps = append(steps, Step{ID: "media-" + ua, Kind: "port-block", Match: rtp, Off: off})
	}
	return steps, nil
}
