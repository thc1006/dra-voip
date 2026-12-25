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

package g0b

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// fakeFilter is tcpdump -r - -w - of filter, terms "tcp port N", "udp
// port N", "udp portrange A-B" and relayFilter's for the later fragments
// of a host joined by " or ", on in. A broken filter
// keeps every packet with "all", or only those to the ports with "dst".
func fakeFilter(t *testing.T, in []byte, filter, broken string) []byte {
	type term struct {
		proto  string
		lo, hi int
	}
	var terms []term
	hosts := map[string]bool{}
	for _, s := range strings.Split(filter, " or ") {
		if h, ok := strings.CutPrefix(s, "(udp and host "); ok {
			h, ok = strings.CutSuffix(h, " and ip[6:2] & 0x1fff != 0)")
			if !ok {
				t.Fatalf("filter %q", filter)
			}
			hosts[h] = true
			continue
		}
		var tm term
		if n, _ := fmt.Sscanf(s, "%s portrange %d-%d", &tm.proto, &tm.lo, &tm.hi); n != 3 {
			if n, _ := fmt.Sscanf(s, "%s port %d", &tm.proto, &tm.lo); n != 2 {
				t.Fatalf("filter %q", filter)
			}
			tm.hi = tm.lo
		}
		terms = append(terms, tm)
	}
	match := func(proto string, port int) bool {
		return slices.ContainsFunc(terms, func(tm term) bool { return tm.proto == proto && port >= tm.lo && port <= tm.hi })
	}
	r, err := pcapgo.NewReader(bytes.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	w := pcapgo.NewWriter(&b)
	if err := w.WriteFileHeader(65535, layers.LinkTypeEthernet); err != nil {
		t.Fatal(err)
	}
	for {
		data, ci, err := r.ReadPacketData()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		p := gopacket.NewPacket(data, layers.LinkTypeEthernet, gopacket.Default)
		ip, _ := p.Layer(layers.LayerTypeIPv4).(*layers.IPv4)
		later := ip.FragOffset > 0 && (hosts[ip.DstIP.String()] || hosts[ip.SrcIP.String()] && broken != "dst")
		proto, src, dst := "", 0, 0
		if l, ok := p.Layer(layers.LayerTypeTCP).(*layers.TCP); ok {
			proto, src, dst = "tcp", int(l.SrcPort), int(l.DstPort)
		} else if l, ok := p.Layer(layers.LayerTypeUDP).(*layers.UDP); ok {
			proto, src, dst = "udp", int(l.SrcPort), int(l.DstPort)
		}
		if broken == "all" || later || match(proto, dst) || match(proto, src) && broken != "dst" {
			if err := w.WritePacket(ci, data); err != nil {
				t.Fatal(err)
			}
		}
	}
	return b.Bytes()
}

// The VM's tcpdump runs the filter on the labeled samples: it must keep
// the gate's TCP to and from each backend port and nothing else, and with
// media also the UDP of each media range and gate ingress, and the later
// fragments of the relays' address.
func TestCheckFilter(t *testing.T) {
	broken := ""
	vms := &fakeVMs{t: t, answer: func(c vmCall) (string, string, error) {
		if c.argv[1] != "-r" {
			return "", "", errors.New("not a filter run")
		}
		return string(fakeFilter(t, c.stdin, c.argv[len(c.argv)-1], broken)), "", nil
	}}
	d := Deps{Exec: vms.exec, SSH: testSSH(t)}
	vm, err := lab.G0b().VM("worker-a")
	if err != nil {
		t.Fatal(err)
	}
	// The second range starts right after the first.
	host := topology.Host{IP: netip.MustParseAddr("10.77.0.11")}
	rs := []topology.Relay{{Host: host, NGPort: 25001, MediaMin: 20000, MediaMax: 20003, Backend: 26450},
		{Host: host, NGPort: 25002, MediaMin: 20004, MediaMax: 20007, Backend: 26439}}
	file := filepath.Join(t.TempDir(), "filter.txt")
	for _, tc := range []struct {
		media      bool
		filter     string
		keep, drop int
	}{
		{false, "tcp port 26450 or tcp port 26439", 4, 3},
		{true, "tcp port 26450 or udp portrange 20000-20003 or udp port 25001 or (udp and host 10.77.0.11 and ip[6:2] & 0x1fff != 0)" +
			" or tcp port 26439 or udp portrange 20004-20007 or udp port 25002", 16, 8},
	} {
		vms.calls = nil
		if err := checkFilter(t.Context(), d, vm, rs, tc.media, file); err != nil {
			t.Fatalf("media %v: %v", tc.media, err)
		}
		if got, want := vms.argvs(), []string{vm.Mgmt.String() + ": tcpdump -r - -w - " + tc.filter}; !slices.Equal(got, want) {
			t.Errorf("media %v: ran %q, want %q", tc.media, got, want)
		}
		b, err := os.ReadFile(file)
		if err != nil || strings.Count(string(b), "keep true, kept true") != tc.keep || strings.Count(string(b), "keep false, kept false") != tc.drop {
			t.Errorf("media %v: filter check %q, %v; want %d kept and %d dropped", tc.media, b, err, tc.keep, tc.drop)
		}
	}
	// A filter that keeps everything keeps what it should drop, and one
	// that keeps one direction drops what it should keep.
	for b, want := range map[string]string{"all": "udp 40000 to 26450, udp 40000 to 26439, tcp 40000 to 10248",
		"dst": "tcp 26450 to 40000, tcp 26439 to 40000"} {
		broken = b
		if err := checkFilter(t.Context(), d, vm, rs, false, file); err == nil || !strings.Contains(err.Error(), "is wrong on "+want) {
			t.Errorf("%s: checkFilter = %v, want %s named", b, err, want)
		}
	}
}
