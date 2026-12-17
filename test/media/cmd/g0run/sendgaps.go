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
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/thc1006/dra-voip/test/media/faults"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// gapsOut is what send-gaps writes.
type gapsOut struct {
	Relay string    `json:"relay"`
	Gaps  []sendGap `json:"gaps"`
}

// sendGap is a gap with its length.
type sendGap struct {
	faults.Gap
	LongestMs float64 `json:"longestMs"`
}

const sendGapsUsage = `usage: g0run send-gaps -dir DIR

send-gaps reads the capture of the finished G0a run in DIR and writes, for
each address that sent RTP or RTCP to relay-1's media ports, the longest
gap between its packets there, of all of them, RTP and RTCP, to stdout as
JSON, with each sender's first and last packet. It starts nothing.
Exit status: 0 on success, 1 when the capture cannot be read, tcpdump
lost packets or did not end cleanly, bridge.pcap is cut, or the output
fails, 2 for a usage error.`

func sendGapsMain(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("send-gaps", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("dir", "", "")
	err := f.Parse(args)
	switch {
	case err != nil:
	case *dir == "":
		err = errors.New("no -dir")
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run send-gaps: %v\n%s\n", err, sendGapsUsage)
		return 2
	}
	udps, err := g0a.ReadBridgeCapture(*dir)
	if err == nil {
		relay := topology.G0a().Relays[0]
		out := gapsOut{Relay: relay.Name}
		for _, g := range faults.SendGaps(udps, relay) {
			out.Gaps = append(out.Gaps, sendGap{g, float64(g.Longest().Microseconds()) / 1000})
		}
		err = json.NewEncoder(stdout).Encode(out)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run send-gaps: %v\n", err)
		return 1
	}
	return 0
}
