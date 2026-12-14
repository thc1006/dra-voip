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

package g0b

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// foreignID names self-test 4b's foreign RTP.
const foreignID = "foreign"

// sendForeign sends RTP of the injector's own to the caller at the RTP
// address of its offer inv, read with error invErr, from the injection
// point for dur (self-test 4b). It returns the injection, on the lab
// host's clock, and keeps what the injector printed as its readings. One
// that could not be sent is recorded, not an error.
func sendForeign(ctx context.Context, d Deps, rc RunContext, inv sipmsg.Message, invErr error, dur time.Duration) (runjson.Injection, error) {
	var sdp sipmsg.SDP
	err := invErr
	if err == nil {
		sdp, err = sipmsg.ParseSDP(inv.Body)
	}
	if err == nil && sdp.Audio == nil {
		err = errors.New("no audio in the caller's offer")
	}
	var out []byte
	if err == nil {
		to := netip.AddrPortFrom(sdp.ConnAddr, sdp.Audio.Port)
		out, err = d.injector(ctx, "foreign", "-from", d.Topology.Injector.IP.String(), "-to", to.String(), "-duration", dur.String())
	}
	in := g0a.InjectorSends(foreignID, "foreign-rtp", out, err, lab.HostRole)
	werr := os.MkdirAll(filepath.Join(rc.Dir, "injections"), 0o755)
	if werr == nil {
		werr = os.WriteFile(filepath.Join(rc.Dir, "injections", foreignID+".readings.txt"), out, 0o644)
	}
	return in, werr
}
