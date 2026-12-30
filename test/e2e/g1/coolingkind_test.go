//go:build e2e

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

package g1

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
	"github.com/thc1006/dra-voip/test/e2e/kind"
)

// coolingVariants are the variants of the Cooling check: one UDP packet
// to the media range of a cooling block, a reset of its counter below
// the base, a new table with the counter at the base, and none of these. A
// new boot while Cooling needs the lab: a kind node keeps the host's boot ID.
var coolingVariants = []string{"inbound", "counter-reset", "table-remade", "quiet"}

// cooling runs the Cooling check on the first worker: relay-1 runs there
// and is deleted, and once the slice shows its block Cooling, the other
// worker sends one UDP packet to the block's first media port in
// inbound, counter-reset resets the block's counter, which a packet sent
// before the delete raised above zero, and table-remade deletes the nft
// table and loads its rules again, with the counter at 0 as before.
func (k *caseRun) cooling(variant string) []Observation {
	node := k.c.Workers[0]
	k.inventory()
	rl := k.relayOn(node)
	c := Cooled{Block: rl.Claim.Status.Allocation.Devices.Results[0].Device}
	eo := k.record(node)
	i := slices.IndexFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == c.Block })
	if i < 0 {
		k.t.Fatalf("%s's record has no block %s", node, c.Block)
	}
	b, err := endpoint.ParseBlockEntry(eo.Spec, eo.Spec.Blocks[i])
	if err != nil {
		k.t.Fatal(err)
	}
	send := func() {
		script := `IO::Socket::INET->new(Proto => "udp", PeerAddr => $ARGV[0])->send("x") or die "send: $!\n"`
		if _, err := k.c.Exec(k.c.Workers[1], "perl", "-MIO::Socket::INET", "-e", script, fmt.Sprintf("%s:%d", b.LocalIP, b.MediaFirst)); err != nil {
			k.t.Fatal(err)
		}
	}
	if variant == "counter-reset" {
		send()
		kind.WaitFor(10*time.Second, func() bool { return k.packets(node, c.Block) > 0 })
	}
	k.snapshot("1-running")
	if _, err := k.c.Kubectl("delete", "-n", "voip-ns1", "pod/relay-1", "--wait=false"); err != nil {
		k.t.Fatal(err)
	}
	if _, ok := kind.WaitFor(120*time.Second, func() bool { return k.taint(node, c.Block) == "Cooling" }); !ok {
		k.t.Logf("%s was not Cooling in the slices within 120 s of relay-1's delete", c.Block)
	}
	c.Before = k.packets(node, c.Block)
	switch variant {
	case "inbound":
		c.Sent, c.Reason = time.Now(), "CoolingInbound"
		send()
	case "counter-reset":
		c.Sent, c.Reason = time.Now(), "CounterReset"
		if _, err := k.c.Exec(node, "nft", "reset", "counter", "inet", nftcount.Table, nftcount.MediaCounter(c.Block)); err != nil {
			k.t.Fatal(err)
		}
	case "table-remade":
		table := k.table(node)
		c.Sent, c.Reason = time.Now(), "CounterReset"
		script := `rules=$(nft -s list table inet "$1") && nft delete table inet "$1" && printf '%s\n' "$rules" | nft -f -`
		if _, err := k.c.Exec(node, "bash", "-c", script, "bash", nftcount.Table); err != nil {
			k.t.Fatal(err)
		}
		c.Remade = k.table(node) != table
	}
	kind.WaitFor(90*time.Second, func() bool { t := k.taint(node, c.Block); return t == "" || t == "Quarantined" })
	c.After = k.packets(node, c.Block)
	k.snapshot("2-after")
	available := k.availableBlocks(node)
	c.Record, c.Quarantines = k.logs()[node], k.quarantines()
	return []Observation{CoolingInbound(c), available}
}

// availableBlocks judges cooling-available of node, for up to 30 s until it
// holds: the node counts its blocks once a 5 s round.
func (k *caseRun) availableBlocks(node string) Observation {
	var o Observation
	var err error
	if _, ok := kind.WaitFor(30*time.Second, func() bool {
		var s Scrapes
		s, err = k.scrapes()
		devices, list := k.devices(node, false)
		o = CoolingAvailable(node, s, list, len(devices))
		return o.Result == "holds"
	}); !ok {
		k.t.Logf("%s after 30 s: %q, scrapes: %v", node, o.Reasons, err)
	}
	return o
}

// table returns the first line of the media counters' table on node, which
// has the table's handle.
func (k *caseRun) table(node string) string {
	out, err := k.c.Exec(node, "nft", "-a", "list", "table", "inet", nftcount.Table)
	line, _, _ := strings.Cut(string(out), "\n")
	if err != nil || !strings.Contains(line, "# handle ") {
		k.t.Fatalf("the table of the media counters on %s: %v in %q", node, err, line)
	}
	return line
}

// packets returns the packets that the media counter of block on node
// counted.
func (k *caseRun) packets(node, block string) uint64 {
	out, err := k.c.Exec(node, "nft", "list", "counter", "inet", nftcount.Table, nftcount.MediaCounter(block))
	if err != nil {
		k.t.Fatal(err)
	}
	var n uint64
	_, rest, _ := strings.Cut(string(out), "packets ")
	if _, err := fmt.Sscan(rest, &n); err != nil {
		k.t.Fatalf("the media counter of %s on %s: %v in %q", block, node, err, out)
	}
	return n
}
