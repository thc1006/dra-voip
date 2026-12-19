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
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// fakeFilter is tcpdump -r - -w - of filter, "tcp port N or ...", on in.
// A broken filter keeps every packet with "all", or only the TCP to the
// ports with "dst".
func fakeFilter(t *testing.T, in []byte, filter, broken string) []byte {
	var ports []int
	for _, term := range strings.Split(filter, " or ") {
		p, err := strconv.Atoi(strings.TrimPrefix(term, "tcp port "))
		if err != nil {
			t.Fatalf("filter %q", filter)
		}
		ports = append(ports, p)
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
		if err != nil {
			break
		}
		tcp, ok := gopacket.NewPacket(data, layers.LinkTypeEthernet, gopacket.Default).Layer(layers.LayerTypeTCP).(*layers.TCP)
		to := ok && slices.Contains(ports, int(tcp.DstPort))
		from := ok && slices.Contains(ports, int(tcp.SrcPort)) && broken != "dst"
		if broken == "all" || to || from {
			if err := w.WritePacket(ci, data); err != nil {
				t.Fatal(err)
			}
		}
	}
	return b.Bytes()
}

// The VM's tcpdump runs the filter on the labeled samples: it must keep
// the gate's TCP to and from each backend port and nothing else.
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
	file := filepath.Join(t.TempDir(), "filter.txt")
	if err := checkFilter(t.Context(), d, vm, []uint16{26450, 26439}, file); err != nil {
		t.Fatal(err)
	}
	if got, want := vms.argvs(), []string{vm.Mgmt.String() + ": tcpdump -r - -w - tcp port 26450 or tcp port 26439"}; !slices.Equal(got, want) {
		t.Errorf("ran %q, want %q", got, want)
	}
	b, err := os.ReadFile(file)
	if err != nil || strings.Count(string(b), "keep true, kept true") != 4 || strings.Count(string(b), "keep false, kept false") != 3 {
		t.Errorf("filter check %q, %v", b, err)
	}
	// A filter that keeps everything keeps what it should drop, and one
	// that keeps one direction drops what it should keep.
	for b, want := range map[string]string{"all": "udp 40000 to 26450, udp 40000 to 26439, tcp 40000 to 10248",
		"dst": "tcp 26450 to 40000, tcp 26439 to 40000"} {
		broken = b
		if err := checkFilter(t.Context(), d, vm, []uint16{26450, 26439}, file); err == nil || !strings.Contains(err.Error(), "is wrong on "+want) {
			t.Errorf("%s: checkFilter = %v, want %s named", b, err, want)
		}
	}
}
