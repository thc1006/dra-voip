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
	"net"
	"net/netip"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// foreignFreq is tone D's, which neither UA of a self-test call plays.
var foreignFreq = tone.Frequencies[3]

func foreign(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("foreign", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	to, from := f.String("to", "", ""), f.String("from", "", "")
	d := f.Duration("duration", 0, "")
	unconnected := f.Bool("unconnected", false, "")
	amplitude := f.Float64("amplitude", g0a.ToneAmplitude, "")
	err := f.Parse(args)
	var dst netip.AddrPort
	switch {
	case err != nil:
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	case *d < inject.PTime || *d%inject.PTime != 0:
		err = fmt.Errorf("duration %v is not a whole number of 20 ms", *d)
	default:
		dst, err = netip.ParseAddrPort(*to)
	}
	var src netip.Addr
	if err == nil && *from != "" {
		src, err = netip.ParseAddr(*from)
	}
	if err != nil {
		return usageError(stderr, err)
	}
	var c *net.UDPConn
	if *unconnected {
		c, err = net.ListenUDP("udp", laddr(src))
	} else {
		c, err = net.DialUDP("udp", laddr(src), net.UDPAddrFromAddrPort(dst))
	}
	if err != nil {
		return failed(stderr, err)
	}
	defer func() { _ = c.Close() }()
	var r [10]byte
	_, _ = rand.Read(r[:]) // never fails
	seq, ts, ssrc := binary.BigEndian.Uint16(r[:]), binary.BigEndian.Uint32(r[2:]), binary.BigEndian.Uint32(r[6:])
	payloads := inject.PCMU(foreignFreq, *amplitude, int(*d/inject.PTime))
	pkts := make([][]byte, len(payloads))
	for i, p := range payloads {
		pkts[i] = inject.Packet(i == 0, seq+uint16(i), ts+uint32(i*inject.Samples), ssrc, p)
	}
	var werr error
	err = inject.NewSender(func(p []byte) error {
		var err error
		if *unconnected {
			_, err = c.WriteToUDPAddrPort(p, dst)
		} else {
			_, err = c.Write(p)
		}
		return err
	}).Stream(ctx, pkts, func(i int, at time.Time) {
		if _, err := fmt.Fprintf(stdout, "sent %d %d %d\n", seq+uint16(i), ts+uint32(i*inject.Samples), at.UnixNano()); werr == nil {
			werr = err
		}
	})
	if err = errors.Join(err, werr); err != nil {
		return failed(stderr, err)
	}
	return 0
}
