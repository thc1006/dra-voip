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

// Package g0a runs and checks the G0a media smoke call on rootless podman.
package g0a

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const (
	// Built by hack/build-images.sh.
	PjsuaImage     = "localhost/dra-voip/pjsua:2.18-35-g24abb067"
	PjsuaDTLSImage = "localhost/dra-voip/pjsua-dtls:2.18-35-g24abb067" // PjsuaImage with OpenSSL
	RTPengineImage = "localhost/dra-voip/rtpengine:mr26.0.1.33"
	// RTPengine263Image has rollback; only tests with the rtpengine263 tag run it.
	RTPengine263Image = "localhost/dra-voip/rtpengine-26.3:mr26.3.1.8"
	// ToneAmplitude is the tone peak of smoke runs; baselines play the
	// oracle's.
	ToneAmplitude = 8192
)

// Call is one call from Caller to Callee, both UA names.
type Call struct {
	Caller, Callee string
	Duration       time.Duration
}

// calleeExtra keeps the callee up longer, so the caller sends the BYE. In the
// lab behind a NAT it keeps the caller up, and the callee sends it.
const calleeExtra = 10 * time.Second

func (c Call) check(t topology.Topology) (caller, callee topology.UA, err error) {
	if c.Duration%time.Second != 0 || c.Duration < 5*time.Second || c.Duration > 30*time.Minute {
		return caller, callee, fmt.Errorf("call duration %v is not whole seconds from 5s to 30m", c.Duration)
	}
	if c.Caller == c.Callee {
		return caller, callee, errors.New("caller and callee are the same UA")
	}
	// pjsua's arguments and URIs carry no port, so pjsua listens on 5060.
	if t.SIPPort != 5060 {
		return caller, callee, fmt.Errorf("SIP port %d: the pjsua arguments support only 5060", t.SIPPort)
	}
	if caller, err = t.UA(c.Caller); err != nil {
		return caller, callee, err
	}
	if callee, err = t.UA(c.Callee); err != nil {
		return caller, callee, err
	}
	for _, u := range []topology.UA{caller, callee} {
		if u.Tone < 0 || u.Tone >= len(tone.Frequencies) {
			return caller, callee, fmt.Errorf("%s has no test tone %d", u.Name, u.Tone)
		}
		if err := checkLogin(t, u); err != nil {
			return caller, callee, err
		}
	}
	if caller.Tone == callee.Tone {
		return caller, callee, fmt.Errorf("%s and %s play the same tone", c.Caller, c.Callee)
	}
	return caller, callee, nil
}

// checkLogin refuses a UA that cannot log in at t's registrar, if t has one.
func checkLogin(t topology.Topology, ua topology.UA) error {
	if t.Registrar.IsValid() && (t.Realm == "" || ua.Auth == nil || ua.Auth.User == "" || ua.Auth.Password == "") {
		return fmt.Errorf("%s has no SIP user and password in a realm at %v", ua.Name, t.Registrar)
	}
	return nil
}

func pjsuaArgs(t topology.Topology, ua topology.UA, d time.Duration) []string {
	ip := ua.IP.String()
	proxy := t.Kamailio.IP
	if t.Registrar.IsValid() {
		proxy = t.Registrar
	}
	args := []string{
		"--null-audio", "--clock-rate=8000", "--play-file=/in/tone.wav", "--auto-play",
		"--rec-file=" + RecFile, "--auto-rec", "--no-vad", "--dis-codec=*", "--add-codec=PCMU",
		"--use-timer=0", "--bound-addr=" + ip, "--ip-addr=" + ip, "--rtp-port=" + strconv.Itoa(int(ua.RTPPort)),
		"--duration=" + strconv.Itoa(int(d.Seconds())), "--outbound=sip:" + proxy.String() + ";lr",
		"--jb-max-size=500", "--ptime=20", "--no-tcp", "--log-file=/run/pjsua/pjsua.log", "--log-level=5",
		"--id=" + uri(t, ua),
	}
	if !t.Registrar.IsValid() {
		return args
	}
	return append(args, "--registrar=sip:"+t.Registrar.String(), "--realm="+t.Realm, "--username="+ua.Auth.User, maskedPassword)
}

// TimerArgs returns args, pjsua's arguments of a call, with session timers
// (RFC 4028) required in place of off, at the shortest interval, 90 s.
func TimerArgs(args []string) []string {
	i := slices.Index(args, "--use-timer=0")
	return slices.Replace(slices.Clone(args), i, i+1, "--use-timer=2", "--timer-se=90", "--timer-min-se=90")
}

// maskedPassword stands for a UA's password in its pjsua arguments, which
// go to the run's log and records.
const maskedPassword = "--password=***"

// Secrets has the argument that ua's pjsua gets in place of maskedPassword.
func Secrets(ua topology.UA) map[string]string {
	if ua.Auth == nil {
		return nil
	}
	return map[string]string{maskedPassword: "--password=" + ua.Auth.Password}
}

// uri is the SIP URI of ua, in the realm of t's registrar if t has one.
func uri(t topology.Topology, ua topology.UA) string {
	if t.Registrar.IsValid() {
		return "sip:" + ua.Auth.User + "@" + t.Realm
	}
	return "sip:" + ua.Name + "@" + ua.IP.String()
}

// SRTPArgs make pjsua require SDES SRTP with SIP over UDP (pjsua.h L333),
// of G2's suite alone.
var SRTPArgs = []string{"--use-srtp=2", "--srtp-secure=0", "--srtp-suite=AES_CM_128_HMAC_SHA1_80"}

// DTLSArgs make the pjsua of PjsuaDTLSImage require DTLS-SRTP with SIP over
// UDP.
var DTLSArgs = []string{"--use-srtp=2", "--srtp-secure=0", "--srtp-keying=1"}

// CallerArgs returns the caller's pjsua arguments.
func CallerArgs(t topology.Topology, c Call) ([]string, error) {
	caller, callee, err := c.check(t)
	if err != nil {
		return nil, err
	}
	return append(pjsuaArgs(t, caller, c.Duration), uri(t, callee)), nil
}

// CalleeArgs returns the callee's pjsua arguments.
func CalleeArgs(t topology.Topology, c Call) ([]string, error) {
	_, callee, err := c.check(t)
	if err != nil {
		return nil, err
	}
	return append(pjsuaArgs(t, callee, c.Duration+calleeExtra), "--auto-answer=200"), nil
}

// Fork is a further branch of a call: Kamailio sends the INVITE to the
// callee's URI also to UA To.
type Fork struct {
	To string
	// ToAnswers makes To answer and the callee only ring; else To rings.
	ToAnswers bool
}

// ForkArgs returns the pjsua arguments of call c's callee and of f.To.
// The UA that answers sends 200; the other sends 180 and rings until
// Kamailio cancels its branch.
func ForkArgs(t topology.Topology, c Call, f Fork) (callee, to []string, err error) {
	caller, cu, err := c.check(t)
	if err != nil {
		return nil, nil, err
	}
	tu, err := t.UA(f.To)
	if err != nil {
		return nil, nil, err
	}
	if err := checkLogin(t, tu); err != nil {
		return nil, nil, err
	}
	// The caller's and the callee's tones also keep the fork off them.
	if tu.Tone < 0 || tu.Tone >= len(tone.Frequencies) || tu.Tone == caller.Tone || tu.Tone == cu.Tone {
		return nil, nil, fmt.Errorf("fork to %s: tone %d is no test tone or is already in the call", f.To, tu.Tone)
	}
	answer, ring := "--auto-answer=200", "--auto-answer=180"
	if f.ToAnswers {
		answer, ring = ring, answer
	}
	d := c.Duration + calleeExtra
	return append(pjsuaArgs(t, cu, d), answer), append(pjsuaArgs(t, tu, d), ring), nil
}

// WrongAdvertisedIP is the address relay-1 puts in its SDP in the M20
// variant with the wrong address: TEST-NET-1 (RFC 5737), which the
// internal network cannot reach, and not another relay's, whose calls
// would get the media.
var WrongAdvertisedIP = netip.AddrFrom4([4]byte{192, 0, 2, 1})

// RelayArgs returns a relay's command line.
func RelayArgs(r topology.Relay) []string { return AdvertisingRelayArgs(r, r.IP) }

// AdvertisingRelayArgs is RelayArgs with the relay putting adv in its SDP
// in place of its own address.
func AdvertisingRelayArgs(r topology.Relay, adv netip.Addr) []string {
	ip := r.IP.String()
	return []string{
		"rtpengine", "--config-file=none", "--foreground", "--log-stderr", "--table=-1",
		"--interface=" + ip + "!" + adv.String(),
		fmt.Sprintf("--port-min=%d", r.MediaMin), fmt.Sprintf("--port-max=%d", r.MediaMax),
		fmt.Sprintf("--listen-ng=%s:%d", ip, r.NGPort),
	}
}

// KamailioArgs returns Kamailio's arguments after the image's entrypoint;
// check only parses the config.
func KamailioArgs(check bool) []string {
	args := []string{"-f", "/cfg/g0.cfg"}
	if check {
		return append([]string{"-c"}, args...)
	}
	return args
}
