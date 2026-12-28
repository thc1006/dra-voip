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

// Command ingress makes its machine the lab's ingress: it forwards a port
// range of a public address to a relay, or takes the range from it.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/nat"
)

const usage = `usage: ingress -public IP -first PORT -last PORT [-to IP]

ingress replaces the forwards of the network namespace it runs in with one:
the UDP to ports first to last of the public address goes to the same port of
-to. Without -to it is dropped, and ingress deletes the flows of the range
from conntrack until none is left. Conntrack's other flows stay; with -to so
do the range's, which go on to the relay they had. It prints as JSON the
flows it deleted, those of the range that are left and the time it ended.
Exit status: 0 when the forward is in place and, without -to, no flow of the
range is left, 1 otherwise, 2 for a usage error.`

// kernel is the namespace's nftables and conntrack; tests fake it.
type kernel struct {
	load   func(rules string) error
	flows  func() ([]nat.Mapping, error)
	delete func([]nat.Mapping) error
}

// record is what ingress prints.
type record struct {
	Forward       nat.Forward
	Deleted, Left []nat.Mapping
	At            time.Time
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, kernel{
		load: func(rules string) error {
			c := exec.Command("nft", "-f", "-")
			c.Stdin = strings.NewReader(rules)
			if out, err := c.CombinedOutput(); err != nil {
				return fmt.Errorf("nft: %w: %s", err, out)
			}
			return nil
		},
		flows:  func() ([]nat.Mapping, error) { return nat.Flows(0) },
		delete: func(ms []nat.Mapping) error { return nat.DeleteFlows(0, ms) },
	}))
}

func run(args []string, stdout, stderr io.Writer, k kernel) int {
	f := flag.NewFlagSet("ingress", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var in nat.Ingress
	var fw nat.Forward
	f.TextVar(&in.Public, "public", netip.Addr{}, "")
	f.TextVar(&fw.To, "to", netip.Addr{}, "")
	first, last := f.Uint("first", 0, ""), f.Uint("last", 0, "")
	err := f.Parse(args)
	if err == nil && (f.NArg() > 0 || !in.Public.Is4() || max(*first, *last) > 65535) {
		err = errors.New("want -public IPv4, -first and -last ports, and no other words")
	}
	fw.First, fw.Last = uint16(*first), uint16(*last)
	in.Forwards = []nat.Forward{fw}
	rules, rerr := in.Ruleset()
	if err := errors.Join(err, rerr); err != nil {
		_, _ = fmt.Fprintf(stderr, "ingress: %v\n%s\n", err, usage)
		return 2
	}
	r, err := apply(k, in, rules)
	if werr := json.NewEncoder(stdout).Encode(r); err == nil {
		err = werr
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ingress: %v\n", err)
		return 1
	}
	return 0
}

// apply loads rules, those of in's one forward, and without a relay to
// forward to deletes the range's flows, three times at most: only a packet
// on its way as the rules changed can make another.
func apply(k kernel, in nat.Ingress, rules string) (record, error) {
	r := record{Forward: in.Forwards[0]}
	if err := k.load(rules); err != nil {
		return r, err
	}
	for try := 0; ; try++ {
		ms, err := k.flows()
		r.Left, r.At = in.Tracked(ms, r.Forward.First, r.Forward.Last), time.Now().UTC()
		if err != nil || r.Forward.To.IsValid() || len(r.Left) == 0 {
			return r, err
		}
		if try == 3 {
			return r, fmt.Errorf("%d flows of the range are left", len(r.Left))
		}
		if err := k.delete(r.Left); err != nil {
			return r, err
		}
		r.Deleted = append(r.Deleted, r.Left...)
	}
}
