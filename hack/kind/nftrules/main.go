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

// Command nftrules prints the nft batch that installs table inet dravoip
// on the kind node NODE: for each block that is not retired in the
// EndpointOwnerships that NODE owns, read as YAML from stdin, the counter
// media-<device name> and the rule that counts the packets to its media
// ports. Rerunning it keeps the counters' values.
//
// With -access, it prints instead the worker's access rules of design
// 7.7 in chains input and output of the same table: only Kamailio at
// KAMAILIO_IP may send to a block's gateIngress, and the counter
// gate-<device name> counts what else is dropped; only the relays' user
// may connect to a block's relayBackend, and only the relays' user may
// send from it. The batch adds no table, so it fails where the table is
// missing. With -remove, it prints the batch that takes them away.
//
// Usage: nftrules -node NODE [-access KAMAILIO_IP | -remove] <manifests.yaml
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/yaml"

	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

func main() {
	node := flag.String("node", "", "the node whose blocks are counted")
	kamailio := flag.String("access", "", "print the access rules, with Kamailio at this IPv4 address")
	removal := flag.Bool("remove", false, "print the removal of the access rules")
	flag.Parse()
	if *node == "" || flag.NArg() > 0 {
		_, _ = fmt.Fprintln(os.Stderr, "usage: nftrules -node NODE [-access KAMAILIO_IP | -remove] <manifests.yaml")
		os.Exit(2)
	}
	write := rules
	switch {
	case *removal:
		write = remove
	case *kamailio != "":
		write = func(w io.Writer, r io.Reader, node string) error { return access(w, r, node, *kamailio) }
	}
	if err := write(os.Stdout, os.Stdin, *node); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "nftrules: %v\n", err)
		os.Exit(1)
	}
}

// owned is a block that node owns, by its device name.
type owned struct {
	name  string
	block endpoint.Block
}

// blocks returns the blocks that are not retired of the
// EndpointOwnerships in r whose last owner is node.
func blocks(r io.Reader, node string) ([]owned, error) {
	var out []owned
	d := yaml.NewYAMLOrJSONDecoder(r, 4096)
	for {
		var raw json.RawMessage
		err := d.Decode(&raw)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		var eo v1alpha1.EndpointOwnership
		if err := json.Unmarshal(raw, &eo); err != nil {
			return nil, err
		}
		if o := eo.Spec.Owners; eo.Kind != "EndpointOwnership" || len(o) == 0 || o[len(o)-1].NodeName != node {
			continue
		}
		for _, e := range eo.Spec.Blocks {
			if e.Retired {
				continue
			}
			b, err := endpoint.ParseBlockEntry(eo.Spec, e)
			if err != nil {
				return nil, fmt.Errorf("%s block %s: %w", eo.Name, e.Name, err)
			}
			// nft takes no quoted name here; ParseBlockEntry keeps it plain.
			out = append(out, owned{e.Name, b})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no blocks of node %s in the input", node)
	}
	return out, nil
}

// rules writes the batch for the blocks of node in r. An add of a counter
// that exists does nothing, and only our chain is flushed.
func rules(w io.Writer, r io.Reader, node string) error {
	bs, err := blocks(r, node)
	if err != nil {
		return err
	}
	var counters, lines []string
	for _, o := range bs {
		counters = append(counters, fmt.Sprintf("add counter inet %s %s\n", nftcount.Table, nftcount.MediaCounter(o.name)))
		lines = append(lines, count(o.name, o.block))
	}
	// Counters come before the rules that name them. Prerouting at raw - 1
	// runs before conntrack, the routing decision and every chain at a
	// standard priority, so a packet any of them drops is counted (design L755).
	_, err = fmt.Fprintf(w, "add table inet %[1]s\n"+
		"add chain inet %[1]s prerouting { type filter hook prerouting priority raw - 1; policy accept; }\n"+
		"%[2]sflush chain inet %[1]s prerouting\n%[3]s", nftcount.Table, strings.Join(counters, ""), strings.Join(lines, ""))
	return err
}

// relayUID is the relays' user, authority.RelayUID, which builds only on
// Linux.
const relayUID = 10001

// accessChains are the chains of the access rules, as nft adds them.
var accessChains = []string{
	"input { type filter hook input priority filter; policy accept; }",
	"output { type filter hook output priority filter; policy accept; }",
}

// accessCounters returns the counters of the access rules for bs.
func accessCounters(bs []owned) []string {
	out := []string{nftcount.BackendRelay, nftcount.BackendSyn, nftcount.BackendListener}
	for _, o := range bs {
		out = append(out, nftcount.GateCounter(o.name))
	}
	return out
}

// access writes the access rules for the blocks of node in r, with
// Kamailio at kamailio. Only the access chains are flushed, so the media
// chain and its counters keep their handles.
func access(w io.Writer, r io.Reader, node, kamailio string) error {
	k, err := netip.ParseAddr(kamailio)
	if err != nil || !k.Is4() {
		return fmt.Errorf("address %q of Kamailio is not an IPv4 address", kamailio)
	}
	bs, err := blocks(r, node)
	if err != nil {
		return err
	}
	t := nftcount.Table
	var b strings.Builder
	for _, c := range accessChains {
		fmt.Fprintf(&b, "add chain inet %s %s\n", t, c)
	}
	for _, c := range accessCounters(bs) {
		fmt.Fprintf(&b, "add counter inet %s %s\n", t, c)
	}
	fmt.Fprintf(&b, "flush chain inet %[1]s input\nflush chain inet %[1]s output\n", t)
	var ports []string
	for _, o := range bs {
		gate := fmt.Sprintf("add rule inet %s input ip daddr %s udp dport %d", t, o.block.LocalIP, o.block.GateIngress.Port)
		fmt.Fprintf(&b, "%[1]s ip saddr %[2]s accept\n%[1]s counter name %[3]q drop\n", gate, k, nftcount.GateCounter(o.name))
		ports = append(ports, strconv.Itoa(int(o.block.RelayBackend.Port)))
	}
	fmt.Fprintf(&b, "add rule inet %s input iif != \"lo\" ip daddr 127.0.0.0/8 drop\n", t)
	// Only a SYN is dropped: orphan, RST and TIME_WAIT packets have no
	// full socket, so no skuid to match.
	set := "{ " + strings.Join(ports, ", ") + " }"
	for _, lo := range []string{"ip daddr 127.0.0.1", "ip6 daddr ::1"} {
		fmt.Fprintf(&b, "add rule inet %s output %s tcp dport %s meta skuid %d counter name %q accept\n", t, lo, set, relayUID, nftcount.BackendRelay)
		fmt.Fprintf(&b, "add rule inet %s output %s tcp dport %s tcp flags & (syn | ack) == syn counter name %q drop\n", t, lo, set, nftcount.BackendSyn)
	}
	fmt.Fprintf(&b, "add rule inet %s output tcp sport %s meta skuid != %d counter name %q drop\n", t, set, relayUID, nftcount.BackendListener)
	_, err = io.WriteString(w, b.String())
	return err
}

// remove writes the batch that takes away the access rules for the
// blocks of node in r. Each object is added before it is deleted, so the
// batch does not fail on one that is missing, and the media chain, its
// counters and the table stay.
func remove(w io.Writer, r io.Reader, node string) error {
	bs, err := blocks(r, node)
	if err != nil {
		return err
	}
	t := nftcount.Table
	var b strings.Builder
	for _, c := range accessChains {
		fmt.Fprintf(&b, "add chain inet %s %s\n", t, c)
	}
	for _, c := range accessCounters(bs) {
		fmt.Fprintf(&b, "add counter inet %s %s\n", t, c)
	}
	for _, c := range accessChains {
		name, _, _ := strings.Cut(c, " ")
		fmt.Fprintf(&b, "flush chain inet %[1]s %[2]s\ndelete chain inet %[1]s %[2]s\n", t, name)
	}
	for _, c := range accessCounters(bs) {
		fmt.Fprintf(&b, "delete counter inet %s %s\n", t, c)
	}
	_, err = io.WriteString(w, b.String())
	return err
}

// count is the rule that counts the media packets of block name to its
// localIP and, when it differs, its advertisedIP.
func count(name string, b endpoint.Block) string {
	daddr := b.LocalIP.String()
	if b.AdvertisedIP != b.LocalIP {
		daddr = "{ " + daddr + ", " + b.AdvertisedIP.String() + " }"
	}
	return fmt.Sprintf("add rule inet %s prerouting ip daddr %s udp dport %d-%d counter name %q\n",
		nftcount.Table, daddr, b.MediaFirst, b.MediaLast, nftcount.MediaCounter(name))
}
