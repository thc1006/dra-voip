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
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// NftHelperImage runs nftclock, which is mounted, not built in.
const NftHelperImage = "localhost/dra-voip/nft-helper:0.1"

// nftTimeout bounds each reply of nftclock, the first with its start.
var nftTimeout = 30 * time.Second

// nftPrep makes the table and chains the injected rules go to: in for
// what reaches relay-1, out for what it sends.
var nftPrep = []string{"add table inet dravoip", "add chain inet dravoip in { type filter hook input priority 0; }",
	"add chain inet dravoip out { type filter hook output priority 0; }"}

// NFTTable is where an NFT's rules go: Prep makes the table, Hold adds to
// its chain Chain, or a match on the output interface to OutChain if set,
// and Counter lists it. Each command nft gets passes Check, if set. Host
// is the machine whose clock nftclock reads.
type NFTTable struct {
	Name, Chain, OutChain, Host string
	Prep                        []string
	Check                       func(cmd string) error
}

// g0aTable is G0a's table in relay-1's network namespace.
var g0aTable = NFTTable{Name: "inet dravoip", Chain: "in", Host: hostRole(), Prep: nftPrep}

// NFTStart starts nftclock with stderr and returns its stdin, its stdout
// and the wait for its end.
type NFTStart func(ctx context.Context, stderr io.Writer) (io.WriteCloser, io.ReadCloser, func() error, error)

// PreBlockID names T5's rule loaded 3 s after the connect.
const PreBlockID = "pre-block"

// PreBlockRule is T5's rule of variant port-block or stop-relay, loaded
// 3 s after the connect, which drops c's media before the injection under
// a counter of its own: for port-block a second port block, for
// stop-relay relay-1's media to the callee. It uses add, as the port
// block does, so the port block comes after it and counts nothing.
func PreBlockRule(t topology.Topology, c Call, variant string) (string, error) {
	rule, err := PortBlockRule(t, c)
	if err != nil {
		return "", err
	}
	switch variant {
	case "port-block":
		return strings.Replace(rule, "dravoip:"+BlockID, "dravoip:"+PreBlockID, 1), nil
	case "stop-relay":
		callee, _ := t.UA(c.Callee) // PortBlockRule checked c
		r := t.Relays[0]
		return fmt.Sprintf(`add rule inet dravoip out ip daddr %s udp sport %d-%d counter drop comment "dravoip:%s"`,
			callee.IP, r.MediaMin, r.MediaMax, PreBlockID), nil
	}
	return "", fmt.Errorf("T5 has no variant %q", variant)
}

// HalfBlockRule is T7's rule: the port block of every second packet, so
// the rest still reaches the callee. Check it with CheckModules.
func HalfBlockRule(t topology.Topology, c Call) (string, error) {
	rule, err := PortBlockRule(t, c)
	return HalfBlock(rule), err
}

// HalfBlock makes a port block rule drop only every second packet.
func HalfBlock(rule string) string {
	return strings.Replace(rule, " counter drop", " numgen inc mod 2 == 0 counter drop", 1)
}

// NFT is nftclock with nft -a -e -i running for the whole call: G0a's in
// the nft-helper container in relay-1's network namespace.
type NFT struct {
	dir    string // the run directory
	table  NFTTable
	in     io.WriteCloser
	lines  chan string // nftclock's stdout, closed at its end
	wait   func() error
	cancel context.CancelFunc
	stderr *bytes.Buffer
	broken error // set once a reply is lost
}

// nftSpec runs nftclock, at host path bin, in relay-1's network namespace.
func nftSpec(t topology.Topology, labels map[string]string, bin string) containers.Spec {
	return containers.Spec{Name: containerName(t, "nft-helper"), Image: NftHelperImage, Labels: labels,
		NetnsOf: containerName(t, t.Relays[0].Name), CapAdd: []string{"NET_ADMIN"},
		Mounts: []containers.Mount{{Host: bin, Container: "/usr/local/bin/nftclock", ReadOnly: true}},
		Args:   []string{"nftclock", "-a"}}
}

// StartNFT runs s attached for run directory dir and makes the table and
// chain. On an error after the start it returns the NFT too, for the
// caller to close.
func StartNFT(ctx context.Context, rt *containers.Runtime, s containers.Spec, dir string) (*NFT, error) {
	return AttachNFT(ctx, func(ctx context.Context, stderr io.Writer) (io.WriteCloser, io.ReadCloser, func() error, error) {
		return rt.RunAttached(ctx, s, stderr)
	}, g0aTable, dir)
}

// AttachNFT starts nftclock with start for table t and run directory dir,
// and makes t's Prep. On an error after the start it returns the NFT too,
// for the caller to close.
func AttachNFT(ctx context.Context, start NFTStart, t NFTTable, dir string) (*NFT, error) {
	ctx, cancel := context.WithCancel(ctx)
	var stderr bytes.Buffer
	in, out, wait, err := start(ctx, &stderr)
	if err != nil {
		cancel()
		return nil, err
	}
	n := &NFT{dir: dir, table: t, in: in, lines: make(chan string, 64), wait: wait, cancel: cancel, stderr: &stderr}
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			n.lines <- sc.Text()
		}
		close(n.lines)
	}()
	for _, c := range t.Prep {
		if _, err := n.do("prep", c); err != nil {
			return n, err
		}
	}
	return n, nil
}

// do sends nftclock's verb with nft command cmd and returns the lines of
// its reply, the last of them ok, end, inject or error; an error line is
// an error too. For inject, verb holds the ID too.
func (n *NFT) do(verb, cmd string) ([]string, error) {
	if n.broken != nil {
		return nil, n.broken
	}
	if n.table.Check != nil {
		if err := n.table.Check(cmd); err != nil {
			return nil, err
		}
	}
	if _, err := io.WriteString(n.in, verb+" "+cmd+"\n"); err != nil {
		n.broken = fmt.Errorf("nftclock: %w", err)
		return nil, n.broken
	}
	timer := time.NewTimer(nftTimeout)
	defer timer.Stop()
	var reply []string
	for {
		select {
		case l, ok := <-n.lines:
			if !ok {
				n.broken = errors.New("nftclock ended")
				return reply, n.broken
			}
			reply = append(reply, l)
			switch {
			case l == "ok" || l == "end" || strings.HasPrefix(l, "inject "):
				return reply, nil
			case strings.HasPrefix(l, "error "):
				return reply, fmt.Errorf("nftclock: %s", l)
			}
		case <-timer.C:
			n.broken = fmt.Errorf("no reply from nftclock to %q in %v", verb+" "+cmd, nftTimeout)
			return reply, n.broken
		}
	}
}

// Inject loads rule, an nft command, as injection id of kind, and returns
// its record without the counter, which the caller reads after the call.
// nftclock's reply goes to the readings file as it is. A rule nft rejects,
// or one that gets no reply, is not observed; the error is only for the
// readings file.
func (n *NFT) Inject(id string, kind runjson.InjectionKind, rule string) (runjson.Injection, error) {
	in, _, err := n.inject(id, kind, rule)
	return in, err
}

// InjectHold is Hold at a time of its own: it injects the drop of what
// match selects as id of kind, and returns its record and the command
// that ends the drop, or no command if nft did not take the drop.
func (n *NFT) InjectHold(id string, kind runjson.InjectionKind, match string) (runjson.Injection, string, error) {
	in, reply, err := n.inject(id, kind, n.holdRule(id, match))
	release, rerr := n.release(id, id, match, reply)
	if release == "" && !in.Observed {
		return in, "", err
	}
	return in, release, errors.Join(err, rerr)
}

// inject is Inject, which also returns nftclock's reply.
func (n *NFT) inject(id string, kind runjson.InjectionKind, rule string) (runjson.Injection, []string, error) {
	role := n.table.Host
	in := runjson.Injection{ID: runjson.ID(id), Kind: kind, Observer: "nftclock", Host: runjson.Name(role),
		Clock: "CLOCK_REALTIME@" + role, Rule: rule, Readings: runjson.ID(id + "-readings")}
	reply, err := n.do("inject "+id, rule)
	werr := n.appendReadings(id, reply)
	var eMin, eMax int64
	if err == nil {
		last := reply[len(reply)-1]
		f := strings.Fields(last)
		ok := len(f) == 4 && f[1] == id
		if ok {
			var err1, err2 error
			eMin, err1 = strconv.ParseInt(f[2], 10, 64)
			eMax, err2 = strconv.ParseInt(f[3], 10, 64)
			ok = err1 == nil && err2 == nil && eMin <= eMax
		}
		if !ok {
			err = fmt.Errorf("nftclock: bad reply %q", last)
		}
	}
	if err != nil {
		in.NotObservedReason = runjson.Line(err.Error())
		if len(reply) > 0 {
			if r, ok := strings.CutPrefix(reply[len(reply)-1], "error "+id+" "); ok {
				in.NotObservedReason = r
			}
		}
		return in, reply, werr
	}
	lo, hi := time.Unix(0, eMin).UTC(), time.Unix(0, eMax).UTC()
	width := float64(eMax-eMin) / float64(time.Millisecond)
	in.Observed = true
	in.EMin, in.EMax = &lo, &hi
	// No ε_rel: the host's clock is the main timeline.
	in.EMinMain, in.EMaxMain = &lo, &hi
	in.WidthMs = &width
	return in, reply, werr
}

// handleOf matches the tag and handle of an added rule's echo.
var handleOf = regexp.MustCompile(`^echo (\S+) add rule .* # handle ([0-9]+)$`)

// Hold drops what match selects in the table's chain before the call (T1)
// and returns the command that ends the drop, for an unblock Inject of id:
// a replace, by the handle nft echoed, with a rule that only counts. The
// replace resets the counter, so read Counter(id) before it.
func (n *NFT) Hold(id, match string) (string, error) {
	reply, err := n.do("prep", n.holdRule(id, match))
	if err := errors.Join(err, n.appendReadings(id, reply)); err != nil {
		return "", err
	}
	return n.release("prep", id, match, reply)
}

// holdRule drops and counts what match selects, as rule id.
func (n *NFT) holdRule(id, match string) string {
	return fmt.Sprintf(`add rule %s %s %s counter drop comment "dravoip:%s"`, n.table.Name, n.chain(match), match, id)
}

// chain is the chain of match: OutChain for one on the output interface,
// which a bridge's prerouting does not know yet.
func (n *NFT) chain(match string) string {
	if n.table.OutChain != "" && strings.HasPrefix(match, "oifname ") {
		return n.table.OutChain
	}
	return n.table.Chain
}

// release is the command that makes hold rule id only count, by the
// handle in the echo of tag in reply.
func (n *NFT) release(tag, id, match string, reply []string) (string, error) {
	for _, l := range reply {
		if m := handleOf.FindStringSubmatch(l); m != nil && m[1] == tag {
			return fmt.Sprintf(`replace rule %s %s handle %s %s counter comment "dravoip:%s"`, n.table.Name, n.chain(match), m[2], match, id), nil
		}
	}
	return "", fmt.Errorf("nft echoed no handle for %q", n.holdRule(id, match))
}

// counterOf matches an injected rule in a listing: its count and its ID.
var counterOf = regexp.MustCompile(`counter packets ([0-9]+) bytes [0-9]+ .*comment "dravoip:([^"]+)"`)

// Counter returns the packet count of the rule of injection id, from a
// listing of the table, which it adds to the injection's readings file.
func (n *NFT) Counter(id string) (int64, error) {
	reply, err := n.do("list", "list table "+n.table.Name)
	err = errors.Join(err, n.appendReadings(id, reply))
	if err != nil {
		return 0, err
	}
	for _, l := range reply {
		if m := counterOf.FindStringSubmatch(l); m != nil && m[2] == id {
			return strconv.ParseInt(m[1], 10, 64)
		}
	}
	return 0, fmt.Errorf("no rule dravoip:%s in the listing", id)
}

// appendReadings adds lines to injections/<id>.readings.txt.
func (n *NFT) appendReadings(id string, lines []string) error {
	name := filepath.Join(n.dir, "injections", id+".readings.txt")
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	var werr error
	for _, l := range lines {
		if _, err := fmt.Fprintln(f, l); err != nil && werr == nil {
			werr = err
		}
	}
	return errors.Join(werr, f.Close())
}

// Close closes nftclock's stdin, which ends it and its container, and
// waits for that, killing it after nftTimeout. It returns what the
// container wrote to stderr.
func (n *NFT) Close() (string, error) {
	_ = n.in.Close()
	kill := time.AfterFunc(nftTimeout, n.cancel)
	defer kill.Stop()
	for range n.lines {
	}
	err := n.wait()
	n.cancel()
	return n.stderr.String(), err
}
