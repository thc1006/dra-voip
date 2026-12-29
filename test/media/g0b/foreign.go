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
// point for dur (self-test 4b). One that could not be sent is recorded,
// not an error.
func sendForeign(ctx context.Context, d Deps, rc RunContext, inv sipmsg.Message, invErr error, dur time.Duration) (runjson.Injection, error) {
	var sdp sipmsg.SDP
	err := invErr
	if err == nil {
		sdp, err = sipmsg.ParseSDP(inv.Body)
	}
	if err == nil && sdp.Audio == nil {
		err = errors.New("no audio in the caller's offer")
	}
	var args []string
	if err == nil {
		to := netip.AddrPortFrom(sdp.ConnAddr, sdp.Audio.Port)
		args = []string{"foreign", "-from", d.Topology.Injector.IP.String(), "-to", to.String(), "-duration", dur.String()}
	}
	return inject(ctx, d, rc, foreignID, "foreign-rtp", args, err)
}

// inject runs the injector with args in the injection point, unless err
// says why it cannot, and returns injection id of kind, on the lab host's
// clock. It keeps what the injector printed as the readings.
func inject(ctx context.Context, d Deps, rc RunContext, id string, kind runjson.InjectionKind, args []string, err error) (runjson.Injection, error) {
	var out []byte
	if err == nil {
		out, err = d.injector(ctx, args...)
	}
	in := g0a.InjectorSends(id, kind, out, err, lab.HostRole)
	werr := os.MkdirAll(filepath.Join(rc.Dir, "injections"), 0o755)
	if werr == nil {
		werr = os.WriteFile(filepath.Join(rc.Dir, "injections", id+".readings.txt"), out, 0o644)
	}
	return in, werr
}
