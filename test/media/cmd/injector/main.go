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

// Command injector sends the traffic the G0 lab injects into a call.
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
)

const usage = `usage: injector foreign [-from IP] -to IP:PORT -duration D [-amplitude A] [-unconnected]
       injector forge -from IP:PORT -to IP:PORT -ssrc N -seq N -ts N -duration D [-freq F] [-amplitude A] [-wrong-key]
       injector replay -pcap FILE -from IP:PORT -to IP:PORT -first N -count K
       injector mark [-from IP] -to IP:PORT -run ID -when before|after

foreign sends RTP with PCMU of tone D, 1987 Hz, peaking at -amplitude
(the UAs' tone peak by default), under a new random SSRC, from
this host's address, or -from, to IP:PORT: one packet of 20 ms for each
20 ms of the duration. Each packet goes out 20 ms after the one before was sent,
never sooner, so a late packet does not start a burst. It prints
"sent SEQ TS UNIXNANO" for each, the time read right before the send.
With -unconnected it sends from an unconnected socket, so that it can
send to a port nothing listens on: that port answers with an ICMP port
unreachable, which fails the next send of a connected socket.

forge sends the same, with a tone of -freq Hz (tone A by default) and no
marker, from the address and port of -from through a raw socket, so it
needs CAP_NET_RAW. Its packets continue a stream whose last packet had
SSRC N, sequence number -seq and timestamp -ts; all three must be given.
With -wrong-key each packet is SRTP, AES_CM_128_HMAC_SHA1_80 under a
master key and salt drawn at random, which the call did not agree on.

replay sends again, unchanged, K RTP or SRTP datagrams from -from to
-to that the capture FILE holds, after the first N of them, from the
address and port of -from through a raw socket, so it needs
CAP_NET_RAW. They go out 20 ms apart, as foreign's do, and it prints the
same lines.

mark sends one UDP datagram, "DRAVOIP-MARK v1 ID before" or "... after",
from this host's address, or -from, to IP:PORT, the discard port of a
relay, which is neither a media nor an NG port. Sent before a call and after it, the two marks bound the capture
of a call that has no traffic of its own to show the capture ran. It
prints "mark WHEN BEFORE AFTER", the times read right before and after
the send.

Exit status: 0 when every packet was sent, 1 on a failure, 2 for a usage
error.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "foreign":
			return foreign(ctx, args[1:], stdout, stderr)
		case "forge":
			return forge(ctx, args[1:], stdout, stderr)
		case "replay":
			return replay(ctx, args[1:], stdout, stderr)
		case "mark":
			return mark(ctx, args[1:], stdout, stderr)
		}
	}
	return usageError(stderr, fmt.Errorf("no foreign, forge, replay or mark: %q", args))
}

// laddr is the address to send from: src, or the kernel's choice of the
// host's address when src is not set.
func laddr(src netip.Addr) *net.UDPAddr {
	if !src.IsValid() {
		return nil
	}
	return net.UDPAddrFromAddrPort(netip.AddrPortFrom(src, 0))
}

func usageError(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "injector: %v\n%s\n", err, usage)
	return 2
}

func failed(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "injector: %v\n", err)
	return 1
}
