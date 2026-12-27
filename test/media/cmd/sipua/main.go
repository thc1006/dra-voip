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

// Command sipua runs one UA of a scripted SIP call, which carries its own
// RTP.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/tone"
)

const usage = `usage: sipua -ua NAME -addr IP:PORT -proxy IP:PORT -tone N -out DIR [-rtp 4000] [-script FILE]
             [-realm REALM -password PASSWORD]

sipua runs one UA of a call as SIP user NAME on the SIP address and the
RTP port, and sends each request through the proxy. With a realm and a
password it registers there first as NAME@REALM, and answers the
challenge of its INVITE. It sends a play file of tone N of
tone.Frequencies with NAME's markers, in PCMU or PCMA as the peer's last
SDP says, and records the RTP that comes in either. With a script it runs
the script's steps, a JSON list of
{"id", "action", "to", "callid", "dir", "code", "delay",
"payload", "video", "file", "timeout"}; it answers the first INVITE it
gets in any case, with the 200 held until an answer step if the script
starts with one. It stops when the call ends; on SIGTERM or SIGINT it
ends the call with a BYE first, or with a CANCEL once its INVITE has a
provisional response. An INVITE with none ends 32 s after it was sent.
An INVITE it got whose 200 is still held gets a 480, or a 487 when the
caller cancels it.
It writes sip.log, steps.jsonl, rtp-out.tsv, rtp-in.tsv and recv.wav into
DIR, and exit-status last.
Exit status: 0 when every step was met, 1 when one was not, 2 for a
usage error, 3 when a log lacks a line, whatever the steps did.`

// playSeconds is the length of the play file, longer than any call of a
// case.
const playSeconds = 1800

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stderr io.Writer) int {
	f := flag.NewFlagSet("sipua", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	ua := f.String("ua", "", "")
	addr := f.String("addr", "", "")
	proxy := f.String("proxy", "", "")
	rtp := f.Uint("rtp", 4000, "")
	n := f.Int("tone", -1, "")
	out := f.String("out", "", "")
	script := f.String("script", "", "")
	realm := f.String("realm", "", "")
	password := f.String("password", "", "")
	err := f.Parse(args)
	c := sipua.Call{User: *ua, RTP: uint16(*rtp), Login: sipua.Login{Realm: *realm, Password: *password}}
	switch {
	case err != nil:
	case *ua == "" || *out == "":
		err = errors.New("no -ua or no -out")
	case (*realm == "") != (*password == ""):
		err = errors.New("-realm and -password go together")
	case *rtp > 65535:
		err = fmt.Errorf("RTP port %d", *rtp)
	case *n < 0 || *n >= len(tone.Frequencies):
		err = fmt.Errorf("tone %d is not one of the %d", *n, len(tone.Frequencies))
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	default:
		if c.SIP, err = netip.ParseAddrPort(*addr); err == nil {
			c.Proxy, err = netip.ParseAddrPort(*proxy)
		}
		if err == nil && *script != "" {
			var b []byte
			if b, err = os.ReadFile(*script); err == nil {
				c.Steps, err = sipua.ReadScript(bytes.NewReader(b))
			}
		}
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "sipua: %v\n%s\n", err, usage)
		return 2
	}
	c.Play = playfile.Spec{UA: *ua, Freq: tone.Frequencies[*n], Amplitude: g0a.ToneAmplitude, Seconds: playSeconds}
	code := 0
	if err := c.Run(ctx, *out); err != nil {
		_, _ = fmt.Fprintf(stderr, "sipua: %v\n", err)
		code = 1
		if errors.Is(err, sipua.ErrLog) {
			code = 3
		}
	}
	if err := os.WriteFile(filepath.Join(*out, "exit-status"), fmt.Appendf(nil, "%d\n", code), 0o644); err != nil {
		_, _ = fmt.Fprintf(stderr, "sipua: %v\n", err)
		return 1
	}
	return code
}
