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

// Command voice-gateway answers one synthetic call from a lab proxy and plays
// a reply when a voice worker suggests it. Without -live it sends no audio.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice"
	"github.com/thc1006/dra-voip/experimental/voice/gateway"
	"github.com/thc1006/dra-voip/experimental/voice/substrate"
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/wav"
)

func checkAddr(a netip.Addr) error {
	if !a.Is4() || (!a.IsPrivate() && !a.IsLoopback()) {
		return fmt.Errorf("%s is not a private or loopback IPv4 address", a)
	}
	return nil
}

func parseAddrPort(s string) (netip.AddrPort, error) {
	a, err := netip.ParseAddrPort(s)
	if err != nil {
		return a, err
	}
	if a.Port() == 0 {
		return a, fmt.Errorf("%s has no port", s)
	}
	return a, checkAddr(a.Addr())
}

// parseRelays reads addresses with commas between them.
func parseRelays(s string) ([]netip.Addr, error) {
	var relays []netip.Addr
	for f := range strings.SplitSeq(s, ",") {
		a, err := netip.ParseAddr(f)
		if err != nil {
			return nil, err
		}
		if err := checkAddr(a); err != nil {
			return nil, err
		}
		relays = append(relays, a)
	}
	return relays, nil
}

func listen(s string) (*net.UDPConn, error) {
	a, err := parseAddrPort(s)
	if err != nil {
		return nil, err
	}
	return net.ListenUDP("udp4", net.UDPAddrFromAddrPort(a))
}

const maxFrames = 500

// prompt returns the frames of a WAV file, or of a 660 Hz tone without one.
func prompt(path string) ([][]byte, error) {
	if path == "" {
		return inject.PCMU(660, 8000, 30), nil
	}
	info, samples, err := wav.Read(path)
	if err != nil {
		return nil, err
	}
	n := len(samples) / inject.Samples
	if info.SampleRate != 8000 || n < 1 || n > maxFrames || len(samples)%inject.Samples != 0 {
		return nil, fmt.Errorf("%s has %d samples at %d Hz, want 1 to %d whole frames of 20 ms at 8000 Hz", path, len(samples), info.SampleRate, maxFrames)
	}
	frames := make([][]byte, n)
	for i := range frames {
		frames[i] = g711.Encode(nil, samples[i*inject.Samples:(i+1)*inject.Samples])
	}
	return frames, nil
}

// backend is the worker at url, or the Actor when one is named.
func backend(url, actor, uid string, c substrate.Client) (voice.Backend, error) {
	given := 0
	for _, v := range []string{actor, uid, c.Atespace, c.Namespace, c.Pool, c.Runtime} {
		if v != "" {
			given++
		}
	}
	switch {
	case given == 0:
		return voice.Trusted{URL: url}, nil
	case given < 6 || url != "":
		return nil, errors.New("an Actor needs -actor, -uid, -atespace, -namespace, -pool and -runtime, and no -worker")
	}
	return voice.ActorBackend{Client: c, Name: actor, UID: uid}, nil
}

func run() error {
	var e gateway.Endpoint
	var c substrate.Client
	sip := flag.String("sip", "127.0.0.1:5092", "address for SIP")
	rtp := flag.String("rtp", "127.0.0.1:30900", "address for RTP")
	proxy := flag.String("proxy", "127.0.0.1:5091", "the one address SIP is taken from")
	relay := flag.String("relay", "127.0.0.1", "the addresses RTP may go to, with commas between them")
	low := flag.Uint("port-min", 20000, "lowest port of each relay")
	high := flag.Uint("port-max", 20255, "highest port of each relay")
	file := flag.String("wav", "", "8 kHz WAV file to play as the reply, in place of a tone")
	twoTones := flag.Bool("two-tones", false, "play 880 Hz in the even turns, to tell a late reply at the receiver")
	program := flag.String("recognizer", "", "program that tells whether the caller's first 1.2 s are the command, or empty to reply at once")
	limit := flag.Duration("limit", 90*time.Second, "how long to run, the wait for the INVITE included")
	worker := flag.String("worker", "", "URL of the worker, or empty for one in this process")
	actor := flag.String("actor", "", "Agent Substrate Actor to ask, which is resumed if suspended")
	uid := flag.String("uid", "", "UID the Actor must have")
	flag.StringVar(&c.Atespace, "atespace", "", "atespace of the Actor")
	flag.StringVar(&c.Namespace, "namespace", "", "namespace of its WorkerPool")
	flag.StringVar(&c.Pool, "pool", "", "its WorkerPool")
	flag.StringVar(&c.Runtime, "runtime", "", "its runtime: gvisor or microvm")
	flag.StringVar(&e.Extension, "extension", "9910", "number to answer")
	flag.DurationVar(&e.Budget, "budget", 500*time.Millisecond, "time for the worker's reply, before the fallback tone")
	flag.DurationVar(&e.Session.Grace, "grace", 0, "how long after -budget the fallback tone may start, or 0 for any time")
	flag.DurationVar(&e.Ring, "ring", 0, "how long to ring before the answer")
	flag.DurationVar(&e.Linger, "linger", 0, "how long to answer repeated requests after the call")
	flag.StringVar(&e.Answered, "answered", "", "existing directory that keeps the calls answered, to refuse them after a restart")
	flag.BoolVar(&e.Session.Live, "live", false, "send the audio")
	flag.StringVar(&e.Session.Tenant, "tenant", "lab", "label for the event log")
	flag.Parse()
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flag.Arg(0))
	}
	if *low < 1 || *low > *high || *high > math.MaxUint16 {
		return errors.New("need 1 <= -port-min <= -port-max <= 65535")
	}
	if e.Budget <= 0 || e.Budget >= *limit {
		return errors.New("need 0 < -budget < -limit")
	}
	if e.Ring < 0 || e.Ring >= *limit || e.Linger < 0 || e.Session.Grace < 0 {
		return errors.New("need 0 <= -ring < -limit, -linger >= 0 and -grace >= 0")
	}
	if e.Extension == "" || strings.Trim(e.Extension, "0123456789") != "" {
		return errors.New("-extension is not a number")
	}
	e.Low, e.High = uint16(*low), uint16(*high)
	var err error
	if e.Proxy, err = parseAddrPort(*proxy); err != nil {
		return err
	}
	if e.Relays, err = parseRelays(*relay); err != nil {
		return err
	}
	if e.Audio, err = prompt(*file); err != nil {
		return err
	}
	if *program != "" {
		e.Recognize = recognizer(*program)
	}
	if *twoTones {
		e.EvenAudio = inject.PCMU(880, 8000, 30)
	}
	if e.Worker, err = backend(*worker, *actor, *uid, c); err != nil {
		return err
	}
	events := json.NewEncoder(os.Stdout)
	e.Session.Record = func(v voice.Event) error {
		v.At = v.At.UTC()
		return events.Encode(v)
	}
	if e.SIP, err = listen(*sip); err != nil {
		return err
	}
	defer func() { _ = e.SIP.Close() }()
	if e.Media, err = listen(*rtp); err != nil {
		return err
	}
	defer func() { _ = e.Media.Close() }()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *limit)
	defer cancel()
	return e.Serve(ctx)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
