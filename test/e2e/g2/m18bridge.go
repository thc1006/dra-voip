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

package g2

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// forgedSSRC is the SSRC of the RTP that M18's bridge variant forges.
const forgedSSRC = 24301

// injected is how many packets m18.sh has each injector command send:
// 200 ms of RTP, one packet for every 20 ms.
const injected = 10

// Bridge is what M18's bridge variant left beyond the worker rules:
// Forged the packets injector forge sent from ua-1 with Kamailio's
// source, Foreign those injector foreign sent from ua-1's own address,
// each to GateAddr, relay-1's gateIngress; Spoofed how many packets the
// lab host's spoof rule of ua-1's tap dropped meanwhile, unless
// Reloaded, when the rule or its table got a new handle, which restarts
// the counter, and SpoofErr why a listing of it could not be read; and
// Tap the UDP datagrams on worker-a's tap, and TapErr when some may be
// missing.
type Bridge struct {
	Access
	GateAddr        netip.AddrPort
	Forged, Foreign int
	Spoofed         int64
	Reloaded        bool
	SpoofErr        error
	Tap             []capture.UDP
	TapErr          error
}

// BridgeSpoof judges m18-bridge-spoof: the lab host's bridge dropped
// every forged packet, none showed on worker-a's tap, and the control
// packets from ua-1's own address crossed the bridge, as relay-1's gate
// counter counted them. Fewer than injected forged or control packets
// in the injector's output, a spoof rule reloaded or not listed, control
// packets the gate counter did not count, or a capture that is missing,
// lost packets or has no control packet voids it. The capture is needed:
// the spoof rule also counts other frames that it drops from ua-1's tap,
// which can hide a forged packet that crossed.
func BridgeSpoof(b Bridge) g1.Observation {
	var fails, voids []string
	if b.Forged < injected || b.Foreign < injected {
		voids = append(voids, fmt.Sprintf("the injector's output shows %d forged and %d control packets, want %d of each", b.Forged, b.Foreign, injected))
	}
	if b.SpoofErr != nil {
		voids = append(voids, b.SpoofErr.Error())
	} else if b.Reloaded {
		voids = append(voids, "the lab host's bridge table was reloaded between its listings")
	} else if b.Spoofed < int64(b.Forged) {
		fails = append(fails, fmt.Sprintf("the bridge's spoof rule dropped %d packets of the %d forged", b.Spoofed, b.Forged))
	}
	if d := b.delta(b.Gate); d < int64(b.Foreign) {
		voids = append(voids, fmt.Sprintf("counter %s counted %d packets of the %d control packets", b.Gate, d, b.Foreign))
	}
	control, forged := false, false
	for _, u := range b.Tap {
		p := u.Payload
		if u.Dst != b.GateAddr || len(p) < 12 || p[0]>>6 != 2 {
			continue
		}
		if binary.BigEndian.Uint32(p[8:12]) != forgedSSRC {
			control = true
		} else if !forged {
			forged = true
			fails = append(fails, fmt.Sprintf("a forged packet from %s reached worker-a's tap at %s", u.Src, u.At.Format("15:04:05.000000")))
		}
	}
	if b.TapErr != nil {
		voids = append(voids, "the capture of worker-a's tap: "+b.TapErr.Error())
	} else if !control {
		voids = append(voids, "the capture of worker-a's tap shows no control packet to the gate")
	}
	return g1.NewObservation("m18-bridge-spoof", fails, voids)
}

// readBridge reads what M18's bridge variant left in dir beyond the
// worker rules a.
func readBridge(dir string, a Access) (Bridge, error) {
	b := Bridge{Access: a}
	var block struct {
		GateIP   string
		GatePort uint16
	}
	if err := ReadJSON(dir, "relay-1-block.json", &block); err != nil {
		return b, err
	}
	ip, err := netip.ParseAddr(block.GateIP)
	if err != nil {
		return b, fmt.Errorf("relay-1-block.json: %w", err)
	}
	b.GateAddr = netip.AddrPortFrom(ip, block.GatePort)
	b.Forged, b.Foreign = sent(dir, "injector-forge.txt"), sent(dir, "injector-foreign.txt")
	var table [2]uint64
	var spoof [2]NftCounter
	for i, when := range []string{"before", "after"} {
		if table[i], spoof[i], err = readSpoof(filepath.Join(dir, "bridge-"+when+".json")); err != nil {
			b.SpoofErr = errors.Join(b.SpoofErr, errors.New(inRun(dir, err)))
		}
	}
	b.Spoofed = int64(spoof[1].Packets) - int64(spoof[0].Packets)
	b.Reloaded = table[1] != table[0] || spoof[1].Handle != spoof[0].Handle
	if b.Tap, b.TapErr = ReadCapture(dir, "lm-worker-a.pcap", "tcpdump.err", g0a.TcpdumpStats); b.TapErr != nil {
		b.TapErr = errors.New(inRun(dir, b.TapErr))
	}
	return b, nil
}

// sent returns how many packets the injector's output in dir's file name
// shows, none for a file that cannot be read.
func sent(dir, name string) int {
	b, _ := os.ReadFile(filepath.Join(dir, name))
	n := 0
	for l := range strings.Lines(string(b)) {
		if strings.HasPrefix(l, "sent ") {
			n++
		}
	}
	return n
}

// readSpoof returns, from file, the output of nft -j list table bridge
// dravoip_lab, the table's handle and the handle and packets of the
// spoof rule of ua-1's tap.
func readSpoof(file string) (uint64, NftCounter, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0, NftCounter{}, err
	}
	var doc struct {
		Nftables []struct {
			Table *struct{ Handle uint64 }
			Rule  *struct {
				Comment string
				Handle  uint64
				Expr    []struct{ Counter *struct{ Packets uint64 } }
			}
		}
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return 0, NftCounter{}, fmt.Errorf("%s: %w", filepath.Base(file), err)
	}
	var table uint64
	for _, o := range doc.Nftables {
		if o.Table != nil {
			table = o.Table.Handle
		}
		if o.Rule == nil || o.Rule.Comment != "dravoip:spoof-lm-ua-1" {
			continue
		}
		for _, e := range o.Rule.Expr {
			if e.Counter != nil {
				return table, NftCounter{o.Rule.Handle, e.Counter.Packets}, nil
			}
		}
	}
	return 0, NftCounter{}, fmt.Errorf("%s: no counter of rule dravoip:spoof-lm-ua-1", filepath.Base(file))
}
