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
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

func replay(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("replay", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	pcap, from, to := f.String("pcap", "", ""), f.String("from", "", ""), f.String("to", "", "")
	first, count := f.Int("first", -1, ""), f.Int("count", 0, "")
	err := f.Parse(args)
	var src, dst netip.AddrPort
	if err == nil {
		src, err = netip.ParseAddrPort(*from)
	}
	if err == nil {
		dst, err = netip.ParseAddrPort(*to)
	}
	switch {
	case err != nil:
	case *pcap == "":
		err = errors.New("no -pcap")
	case !src.Addr().Is4() || !dst.Addr().Is4():
		err = fmt.Errorf("%v or %v is not IPv4", src, dst)
	case *first < 0 || *count < 1:
		err = fmt.Errorf("-first %d or -count %d out of range", *first, *count)
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	}
	if err != nil {
		return usageError(stderr, err)
	}
	udps, _, err := capture.ReadUDP(*pcap)
	var pkts [][]byte
	if err == nil {
		pkts, err = captured(udps, src, dst, *first, *count)
	}
	if err == nil {
		err = sendRaw(ctx, src, dst, pkts, stdout)
	}
	if err != nil {
		return failed(stderr, err)
	}
	return 0
}

// captured returns the payloads of count RTP datagrams from src to dst in
// udps, after the first such datagrams.
func captured(udps []capture.UDP, src, dst netip.AddrPort, first, count int) ([][]byte, error) {
	var out [][]byte
	n := 0
	for _, u := range udps {
		if u.Src != src || u.Dst != dst {
			continue
		}
		if _, _, err := rtp.Parse(u.Payload); err != nil {
			continue
		}
		if n++; n > first {
			out = append(out, u.Payload)
		}
		if len(out) == count {
			return out, nil
		}
	}
	return nil, fmt.Errorf("%d RTP datagrams from %v to %v, want %d", n, src, dst, first+count)
}
