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
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// foreignID names self-test 4b's foreign RTP, forgeID T9's forged RTP.
const (
	foreignID = "foreign"
	forgeID   = "forge"
)

// runForeignRTP runs call c as RunM01 does, and 5 s after the connect,
// after the run's query, the injector, at host path bin, sends RTP of its
// own to the caller's RTP address from its SDP until 2 s before the
// caller hangs up, as the host clock counts at its start (self-test 4b).
func runForeignRTP(ctx context.Context, d deps, dir, runID string, c Call, bin string) (Session, error) {
	t := topology.G0a()
	calleeArgs, _ := CalleeArgs(t, c)
	callerArgs, _ := CallerArgs(t, c)
	d.extra, d.nft = 1, true
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		return r.call(ctx, c, callerArgs, calleeArgs, func(ctx context.Context) error {
			at, err := r.connect(ctx, c)
			if err != nil {
				return err
			}
			if err := r.block(ctx, nil, c, withQuery(d, nil)); err != nil {
				return err
			}
			r.until(at.Add(QueryAfter))
			end := at.Add(c.Duration - 2*time.Second)
			return r.foreign(ctx, c, bin, end.Sub(r.d.now()).Truncate(20*time.Millisecond))
		})
	})
}

// foreign sends RTP of its own to c's caller, from the injector's
// address, for d.
func (r *runner) foreign(ctx context.Context, c Call, bin string, d time.Duration) error {
	var to netip.AddrPort
	inv, err := CallerInvite(ctx, filepath.Join(r.dir, "capture/bridge.pcap"), r.t, c, r.captureEnded)
	var sdp sipmsg.SDP
	if err == nil {
		sdp, err = sipmsg.ParseSDP(inv.Body)
	}
	if err == nil && sdp.Audio == nil {
		err = errors.New("no audio in the caller's offer")
	}
	if err == nil {
		to = netip.AddrPortFrom(sdp.ConnAddr, sdp.Audio.Port)
	}
	return r.injector(ctx, bin, foreignID, "foreign-rtp", nil, err, "foreign", "-to", to.String(), "-duration", d.String())
}

// forge continues relay-1's last RTP to c's callee in the capture, from
// relay-1's address and port, with the caller's tone, for d (T9).
func (r *runner) forge(ctx context.Context, c Call, bin string, d time.Duration) error {
	caller, _ := r.t.UA(c.Caller)
	callee, _ := r.t.UA(c.Callee)
	relay, to := r.t.Relays[0].IP, netip.AddrPortFrom(callee.IP, callee.RTPPort)
	var from netip.AddrPort
	var h rtp.Header
	err := follow(ctx, filepath.Join(r.dir, "capture/bridge.pcap"), r.captureEnded, 5*time.Second, func(udps []capture.UDP) bool {
		for _, u := range udps {
			if hh, _, err := rtp.Parse(u.Payload); err == nil && u.Src.Addr() == relay && u.Dst == to {
				from, h = u.Src, hh
			}
		}
		return from.IsValid()
	})
	if err != nil {
		err = fmt.Errorf("no RTP from %s to %s: %w", relay, to, err)
	}
	return r.injector(ctx, bin, forgeID, "forged-rtp", []string{"NET_RAW"}, err, "forge", "-from", from.String(), "-to", to.String(),
		"-ssrc", fmt.Sprint(h.SSRC), "-seq", fmt.Sprint(h.Seq), "-ts", fmt.Sprint(h.Timestamp),
		"-duration", d.String(), "-freq", fmt.Sprint(tone.Frequencies[caller.Tone]))
}

// injector runs injector with args in a one-shot container at the
// injector's address, with capabilities caps, as injection id of kind,
// unless err says why it cannot. The output goes to the readings, and the
// first two sends bound the first packet's. An injection it could not
// make is recorded, not an error.
func (r *runner) injector(ctx context.Context, bin, id string, kind runjson.InjectionKind, caps []string, err error, args ...string) error {
	sum, _, herr := HashFile(bin)
	if herr != nil {
		return r.step("hash injector", herr)
	}
	r.logf("injector %s, sha256 %s", bin, sum)
	var out []byte
	if err == nil {
		out, err = r.runInjector(ctx, bin, caps, args...)
	}
	in := InjectorSends(id, kind, out, err, hostRole())
	if in.Observed {
		// No ε_rel: the host's clock is the main timeline.
		width := float64(in.EMax.Sub(*in.EMin)) / float64(time.Millisecond)
		in.EMinMain, in.EMaxMain, in.WidthMs = in.EMin, in.EMax, &width
	}
	r.rec.Call.Injections = append(r.rec.Call.Injections, in)
	r.logf("inject %s: observed %v %s", id, in.Observed, in.NotObservedReason)
	werr := os.MkdirAll(filepath.Join(r.dir, "injections"), 0o755)
	if werr == nil {
		werr = os.WriteFile(filepath.Join(r.dir, "injections", id+".readings.txt"), out, 0o644)
	}
	return r.step("write "+string(in.Readings), werr)
}

// InjectorSends is injection id of kind that the injector, on host's
// clock, printed as out, exiting with err: observed from its first send to
// its second, which bound the first packet's, once it sent two.
func InjectorSends(id string, kind runjson.InjectionKind, out []byte, err error, host string) runjson.Injection {
	in := runjson.Injection{ID: runjson.ID(id), Kind: kind, Observer: "injector", Host: runjson.Name(host),
		Clock: "CLOCK_REALTIME@" + host, Readings: runjson.ID(id + "-readings")}
	var sent []time.Time
	for l := range strings.Lines(string(out)) {
		if f := strings.Fields(l); len(f) == 4 && f[0] == "sent" {
			ns, perr := strconv.ParseInt(f[3], 10, 64)
			err = errors.Join(err, perr)
			sent = append(sent, time.Unix(0, ns).UTC())
		}
	}
	if err == nil && len(sent) < 2 {
		err = fmt.Errorf("%d packets sent", len(sent))
	}
	if err != nil {
		in.NotObservedReason = runjson.Line(err.Error())
		return in
	}
	in.Observed, in.EMin, in.EMax = true, &sent[0], &sent[1]
	return in
}

// runInjector runs injector, at host path bin, with args in a one-shot
// container at the injector's address, with capabilities caps. The run's
// capture directory is at /capture, for a replay.
func (r *runner) runInjector(ctx context.Context, bin string, caps []string, args ...string) ([]byte, error) {
	s := containers.Spec{Name: containerName(r.t, "injector"), Image: NftHelperImage, Labels: r.labels,
		Network: r.t.Network, IP: r.t.Injector.IP, CapAdd: caps,
		Mounts: []containers.Mount{{Host: bin, Container: "/usr/local/bin/injector", ReadOnly: true},
			{Host: filepath.Join(r.dir, "capture"), Container: "/capture", ReadOnly: true}},
		Args: append([]string{"injector"}, args...)}
	if err := r.room(); err != nil {
		return nil, err
	}
	r.containers = append(r.containers, s.Name)
	r.live++
	out, err := r.rt.RunOnce(ctx, r.byID(s))
	r.live--
	return out, err
}

// markersFile holds what the injector printed for a run's markers, which
// go to DiscardPort on relay-1.
const (
	markersFile = "capture/markers.txt"
	DiscardPort = 9
)

// ParseMark returns the marker for side that injector mark printed as
// out, sent when the injector last read its clock before the send.
func ParseMark(out []byte, side runjson.MarkerSide) (runjson.Marker, error) {
	f := strings.Fields(string(out))
	if len(f) != 4 || f[0] != "mark" || f[1] != string(side) {
		return runjson.Marker{}, fmt.Errorf("injector printed %q", out)
	}
	ns, err := strconv.ParseInt(f[2], 10, 64)
	return runjson.Marker{ID: "mark-" + string(side), Side: side, SentAt: time.Unix(0, ns).UTC()}, err
}

// mark sends the marker for side from the injector, at host path bin, to
// relay-1's discard port: for a call with no traffic of its own, markers
// before and after it show the capture ran (8.1). One it could not send
// is a problem of the run, which goes on.
func (r *runner) mark(ctx context.Context, bin string, side runjson.MarkerSide) error {
	sum, _, err := HashFile(bin)
	if err != nil {
		return r.step("hash injector", err)
	}
	r.logf("injector %s, sha256 %s", bin, sum)
	to := netip.AddrPortFrom(r.t.Relays[0].IP, DiscardPort)
	out, err := r.runInjector(ctx, bin, nil, "mark", "-to", to.String(), "-run", r.runID, "-when", string(side))
	var m runjson.Marker
	if err == nil {
		m, err = ParseMark(out, side)
	}
	if err != nil {
		r.problem(fmt.Sprintf("marker %s: %v", side, err))
		return nil
	}
	r.rec.Call.Markers = append(r.rec.Call.Markers, m)
	w, err := os.OpenFile(filepath.Join(r.dir, markersFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = w.Write(out)
		err = errors.Join(err, w.Close())
	}
	return r.step("mark "+string(side), err)
}
