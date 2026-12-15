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

package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/netip"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/srtp"
	"github.com/thc1006/dra-voip/test/media/tone"
)

func forge(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("forge", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	from, to := f.String("from", "", ""), f.String("to", "", "")
	ssrc, seq, ts := f.Uint64("ssrc", 0, ""), f.Uint64("seq", 0, ""), f.Uint64("ts", 0, "")
	freq := f.Float64("freq", tone.Frequencies[0], "")
	amplitude := f.Float64("amplitude", g0a.ToneAmplitude, "")
	d := f.Duration("duration", 0, "")
	wrongKey := f.Bool("wrong-key", false, "")
	err := f.Parse(args)
	// Zero is a valid SSRC, sequence number and timestamp, so a missing one
	// cannot be told by its value.
	given := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	var src, dst netip.AddrPort
	if err == nil {
		src, err = netip.ParseAddrPort(*from)
	}
	if err == nil {
		dst, err = netip.ParseAddrPort(*to)
	}
	switch {
	case err != nil:
	case !given["ssrc"] || !given["seq"] || !given["ts"]:
		err = errors.New("-ssrc, -seq and -ts must all be given")
	case !src.Addr().Is4() || !dst.Addr().Is4():
		err = fmt.Errorf("%v or %v is not IPv4", src, dst)
	case *ssrc > math.MaxUint32 || *seq > math.MaxUint16 || *ts > math.MaxUint32:
		err = fmt.Errorf("ssrc %d, seq %d or ts %d out of range", *ssrc, *seq, *ts)
	case *d < inject.PTime || *d%inject.PTime != 0:
		err = fmt.Errorf("duration %v is not a whole number of 20 ms", *d)
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	}
	if err != nil {
		return usageError(stderr, err)
	}
	pkts, err := stream(uint32(*ssrc), uint16(*seq), uint32(*ts), *freq, *amplitude, int(*d/inject.PTime), *wrongKey)
	if err != nil {
		return failed(stderr, err)
	}
	if err := sendRaw(ctx, src, dst, pkts, stdout); err != nil {
		return failed(stderr, err)
	}
	return 0
}

// sendRaw sends pkts, RTP or SRTP, from src to dst as inject.Sender.Stream
// does, through a raw socket, and prints "sent SEQ TS UNIXNANO" for each.
func sendRaw(ctx context.Context, src, dst netip.AddrPort, pkts [][]byte, stdout io.Writer) error {
	// IP_HDRINCL: the source address is another host's, not this one's.
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_UDP)
	if err == nil {
		err = unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_HDRINCL, 1)
	}
	if err != nil {
		return fmt.Errorf("raw socket, which needs CAP_NET_RAW: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()
	to4 := &unix.SockaddrInet4{Addr: dst.Addr().As4()}
	var werr error
	err = inject.NewSender(func(p []byte) error {
		return unix.Sendto(fd, inject.Datagram(src, dst, p), 0, to4)
	}).Stream(ctx, pkts, func(i int, at time.Time) {
		p := pkts[i]
		if _, err := fmt.Fprintf(stdout, "sent %d %d %d\n", binary.BigEndian.Uint16(p[2:]), binary.BigEndian.Uint32(p[4:]), at.UnixNano()); werr == nil {
			werr = err
		}
	})
	return errors.Join(err, werr)
}

// forgeries returns n packets of 20 ms of a tone at freq that continue a
// stream whose last packet had seq and ts.
func forgeries(ssrc uint32, seq uint16, ts uint32, freq, amplitude float64, n int) [][]byte {
	out := inject.PCMU(freq, amplitude, n)
	for i, p := range out {
		out[i] = inject.Packet(false, seq+1+uint16(i), ts+uint32((i+1)*inject.Samples), ssrc, p)
	}
	return out
}

// stream returns the forgeries, as SRTP under a random master key, which
// no call has, when wrongKey is set.
func stream(ssrc uint32, seq uint16, ts uint32, freq, amplitude float64, n int, wrongKey bool) ([][]byte, error) {
	pkts := forgeries(ssrc, seq, ts, freq, amplitude, n)
	if !wrongKey {
		return pkts, nil
	}
	key := make([]byte, srtp.KeyLen)
	_, _ = rand.Read(key)
	return protect(pkts, key)
}

// protect returns pkts as SRTP under master key and salt key, with
// rollover counter 0.
func protect(pkts [][]byte, key []byte) ([][]byte, error) {
	c, err := srtp.New(key)
	if err != nil {
		return nil, err
	}
	out := make([][]byte, len(pkts))
	for i, p := range pkts {
		if out[i], err = c.Protect(p, 0); err != nil {
			return nil, err
		}
	}
	return out, nil
}
