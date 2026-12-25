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
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// NGRequest is the NG request that run.json records.
type NGRequest = runjson.NGRequest

// NGSizes holds the NG requests of a run. A retransmission is a request of
// its own but reuses the cookie, so NGCommands counts distinct cookies.
type NGSizes struct {
	NGRequests []NGRequest `json:"ngRequests"`
	NGCommands int         `json:"ngCommands"`
	MaxBytes   int         `json:"maxBytes"`
}

// MeasureNGSizes returns every NG request from Kamailio to a relay's NG
// port in the capture of the finished run in dir, pings included. It
// returns none if ReadBridgeCapture refuses the capture or a request does
// not parse.
func MeasureNGSizes(dir string, t topology.Topology) (NGSizes, error) {
	udps, err := ReadBridgeCapture(dir)
	if err != nil {
		return NGSizes{}, err
	}

	var s NGSizes
	cookies := map[string]bool{}
	for i, u := range udps {
		r := slices.IndexFunc(t.Relays, func(r topology.Relay) bool { return u.Dst == netip.AddrPortFrom(r.IP, r.NGPort) })
		if r < 0 || u.Src.Addr() != t.Kamailio.IP {
			continue
		}
		relay := t.Relays[r].Name
		m, err := parseNG(u.Payload)
		if err != nil {
			// Not err: it may quote the payload.
			return NGSizes{}, fmt.Errorf("UDP datagram %d to %s: not an NG message", i+1, relay)
		}
		cmd := m.dict["command"]
		if !utf8.ValidString(cmd) || strings.TrimSpace(cmd) == "" || strings.ContainsFunc(cmd, unicode.IsControl) {
			return NGSizes{}, fmt.Errorf("UDP datagram %d to %s: no valid NG command", i+1, relay)
		}
		cookies[m.cookie] = true
		s.NGRequests = append(s.NGRequests, NGRequest{At: u.At, Relay: relay, Command: cmd, Bytes: len(u.Payload)})
		s.MaxBytes = max(s.MaxBytes, len(u.Payload))
	}
	if len(s.NGRequests) == 0 {
		return NGSizes{}, errors.New("no NG requests from Kamailio to a relay")
	}
	s.NGCommands = len(cookies)
	return s, nil
}

// ReadBridgeCapture returns the datagrams of bridge.pcap of the finished
// run in dir. It refuses a capture that tcpdumpFrames refuses, and one that
// is cut or holds other than the frames tcpdump captured.
func ReadBridgeCapture(dir string) ([]capture.UDP, error) {
	dir = filepath.Join(dir, "capture")
	frames, err := tcpdumpFrames(dir)
	if err != nil {
		return nil, err
	}
	udps, st, err := capture.ReadUDP(filepath.Join(dir, "bridge.pcap"))
	switch {
	case err != nil:
		return nil, err
	case st.IncompleteTail:
		return nil, errors.New("bridge.pcap ends inside a record")
	case st.Truncated > 0:
		return nil, fmt.Errorf("%d frames cut short", st.Truncated)
	case st.FragmentsDropped > 0:
		return nil, fmt.Errorf("%d fragments not put together", st.FragmentsDropped)
	// A file that lost whole records at its end still reads cleanly.
	case st.Frames != frames:
		return nil, fmt.Errorf("tcpdump captured %d frames, bridge.pcap holds %d", frames, st.Frames)
	}
	return udps, nil
}

var (
	tcpdumpListening = regexp.MustCompile(`^tcpdump: listening on [^[:space:],]+(,.*)?$`)
	tcpdumpCount     = regexp.MustCompile(`^([0-9]+) packets? (captured|received by filter|dropped by kernel|dropped by interface)$`)
)

// tcpdumpFrames checks how the tcpdump of a capture directory ended and
// returns the frames it captured. It needs exit status 0 and statistics
// that TcpdumpStats accepts.
func tcpdumpFrames(dir string) (int, error) {
	code, err := os.ReadFile(filepath.Join(dir, "tcpdump.exit"))
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(string(code)) != "0" {
		return 0, errors.New("tcpdump did not exit with status 0")
	}
	stderr, err := os.ReadFile(filepath.Join(dir, "tcpdump.stderr"))
	if err != nil {
		return 0, err
	}
	return TcpdumpStats(string(stderr))
}

// TcpdumpStats returns the frames tcpdump captured, by what it printed on
// stderr. It needs one listening line, a kernel drop count of 0, no
// interface drops, and every packet the filter received captured. From
// libpcap 1.11.1 on, the interface count of a promiscuous capture
// includes the interface's rx_dropped, which also counts packets dropped
// for other reasons, so a capture that lost nothing can fail there.
func TcpdumpStats(stderr string) (int, error) { return tcpdumpStats(stderr, true) }

// TcpdumpLoopbackStats is TcpdumpStats for a capture on lo or any, whose
// filter also receives the copies of loopback packets that libpcap leaves
// out: it takes any received count.
func TcpdumpLoopbackStats(stderr string) (int, error) { return tcpdumpStats(stderr, false) }

func tcpdumpStats(stderr string, all bool) (int, error) {
	var err error
	listening := false
	counts := map[string]int{}
	for l := range strings.Lines(stderr) {
		l = strings.TrimRight(l, "\r\n")
		if tcpdumpListening.MatchString(l) {
			if listening {
				return 0, errors.New("tcpdump printed more than one listening line")
			}
			listening = true
			continue
		}
		m := tcpdumpCount.FindStringSubmatch(l)
		if m == nil {
			// A count that does not parse could hide a loss.
			if strings.Contains(l, " captured") || strings.Contains(l, " received by ") || strings.Contains(l, " dropped by ") {
				return 0, fmt.Errorf("malformed tcpdump count %q", l)
			}
			continue
		}
		if !listening {
			return 0, errors.New("tcpdump count before the listening line")
		}
		kind := m[2]
		if _, ok := counts[kind]; ok {
			return 0, fmt.Errorf("more than one tcpdump %q count", kind)
		}
		if counts[kind], err = strconv.Atoi(m[1]); err != nil {
			return 0, fmt.Errorf("tcpdump %q count out of range", kind)
		}
	}
	kernel, kernelOK := counts["dropped by kernel"]
	frames, framesOK := counts["captured"]
	received, receivedOK := counts["received by filter"]
	switch {
	case !listening:
		return 0, errors.New("tcpdump printed no listening line")
	case !kernelOK:
		return 0, errors.New("tcpdump printed no kernel drop count")
	case kernel != 0:
		return 0, fmt.Errorf("tcpdump kernel drop count is %d", kernel)
	case counts["dropped by interface"] != 0:
		return 0, fmt.Errorf("tcpdump interface drop count is %d", counts["dropped by interface"])
	case !framesOK:
		return 0, errors.New("tcpdump printed no captured count")
	case !receivedOK:
		return 0, errors.New("tcpdump printed no received count")
	// On Linux a packet still unread when tcpdump stops is received, yet
	// neither captured nor dropped.
	case all && received != frames+kernel:
		return 0, fmt.Errorf("tcpdump captured %d of the %d packets its filter received", frames, received)
	}
	return frames, nil
}
