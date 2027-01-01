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
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// NftTable is table inet dravoip on a worker, as nft -j lists it: its
// handle, chains and counters, or Unread, why there is no listing.
type NftTable struct {
	Handle   uint64
	Chains   []string
	Counters map[string]NftCounter
	Unread   string
}

// NftCounter is a named counter of an NftTable.
type NftCounter struct {
	Handle, Packets uint64
}

// The times at which M18 lists a worker's table.
const (
	beforeAccess = iota
	installed
	tested
	removed
)

// Access is what M18's worker variant left. Tables are each worker's
// table at the times above. On Worker, relay-1's node, Pings are the
// replies to NG pings to relay-1's gateIngress, "timeout" when none came,
// from Kamailio's address ("control") and from elsewhere ("foreign");
// Connects how each connection to relay-1's relayBackend ended, by who
// made it ("root", "nobody", "port-forward"), and Echo how the
// connection to a listener of another user on a backend port ended, each
// as m18.sh's connect prints it; Cut has the files of these records, such
// as "connect-root", that lack their last newline, and NoForward is why
// kubectl's log does not show that it forwarded its connection. Gate is the counter of
// relay-1's gate, KamailioIP Kamailio's address in the release,
// KamailioSockets the local addresses of its UDP sockets, RouteSources
// the source its node's routes give to each gate's address, and
// Quarantines the BlockQuarantines at the end. Unread says which of the
// files behind these last four could not be read whole, and why.
type Access struct {
	Tables          map[string][4]NftTable
	Worker, Gate    string
	Pings           map[string]string
	Connects        map[string]string
	Echo            string
	Cut             map[string]bool
	NoForward       string
	KamailioIP      string
	KamailioSockets []string
	RouteSources    map[string]string
	Quarantines     []v1alpha1.BlockQuarantine
	Unread          []string
}

// accessRules reports whether t has the access rules of nftrules.
func (t NftTable) accessRules() bool {
	_, ok := t.Counters[nftcount.BackendSyn]
	return ok && slices.Contains(t.Chains, "input") && slices.Contains(t.Chains, "output")
}

// rulesGone returns why relay-1's worker may have lacked the access rules
// while the requests ran, or "" when the listings before and after them
// both have the rules, in one table.
func (a Access) rulesGone() string {
	in, after := a.Tables[a.Worker][installed], a.Tables[a.Worker][tested]
	if in.accessRules() && after.accessRules() && in.Handle == after.Handle {
		return ""
	}
	seen := func(t NftTable) string {
		switch {
		case t.Unread != "":
			return "not listed: " + t.Unread
		case t.accessRules():
			return fmt.Sprintf("there, in table %d", t.Handle)
		}
		return fmt.Sprintf("not there: table %d with chains %v", t.Handle, t.Chains)
	}
	return fmt.Sprintf("%s: once installed, the access rules were %s; after the requests, they were %s", a.Worker, seen(in), seen(after))
}

// RulesHeld judges m18-rules: relay-1's worker had the access rules from
// before the requests until after them. It only voids.
func RulesHeld(a Access) g1.Observation {
	var voids []string
	if why := a.rulesGone(); why != "" {
		voids = append(voids, why)
	}
	return g1.NewObservation("m18-rules", nil, voids)
}

// gotThrough judges kind, one of the rows below, from its voids and
// through, what the access rules should have stopped. That fails only if
// the worker had the rules, and voids otherwise.
func (a Access) gotThrough(kind string, fails, through, voids []string) g1.Observation {
	if a.rulesGone() == "" {
		return g1.NewObservation(kind, append(fails, through...), voids)
	}
	return g1.NewObservation(kind, fails, append(voids, through...))
}

// AccessSetup judges m18-setup: Kamailio sends from the address of the
// release, as the control ping does: its sockets were listed, none is bound
// to another address, and the routes to the gates of both relays take that
// source. Both workers' tables were listed, each with media counters. The
// access rules were listed once installed and gone once removed, and each
// worker's table and media counters kept their handles, with no counter
// reset quarantining a block. It only voids, also for a file that is
// missing or cut, and hides no request that got through.
func AccessSetup(a Access) g1.Observation {
	voids := slices.Clone(a.Unread)
	if len(a.KamailioSockets) == 0 {
		voids = append(voids, "no socket of Kamailio was listed")
	}
	if len(a.Tables) != 2 {
		voids = append(voids, fmt.Sprintf("the tables of %d workers were listed, not of both", len(a.Tables)))
	}
	for _, l := range a.KamailioSockets {
		if ip, _, _ := strings.Cut(l, ":"); ip != a.KamailioIP && ip != "0.0.0.0" && ip != "*" {
			voids = append(voids, fmt.Sprintf("a socket of Kamailio is bound to %s, not %s", l, a.KamailioIP))
		}
	}
	lab := topology.G0b()
	if n := len(lab.Relays); len(a.RouteSources) != n {
		voids = append(voids, fmt.Sprintf("the routes of Kamailio's node to %d gates were recorded, not to the %d of both relays", len(a.RouteSources), n))
	}
	for _, r := range lab.Relays {
		// Kind gives its nodes other addresses.
		if _, ok := a.RouteSources[r.IP.String()]; !ok && a.KamailioIP == lab.Kamailio.IP.String() {
			voids = append(voids, fmt.Sprintf("no route of Kamailio's node to the gate of %s at %s was recorded", r.Name, r.IP))
		}
	}
	for gate, src := range a.RouteSources {
		if src != a.KamailioIP {
			voids = append(voids, fmt.Sprintf("the route to gate %s takes source %s, not %s", gate, src, a.KamailioIP))
		}
	}
	for _, w := range slices.Sorted(maps.Keys(a.Tables)) {
		t := a.Tables[w]
		unread := len(voids)
		for _, l := range t {
			if l.Unread != "" {
				voids = append(voids, w+": a table was not listed: "+l.Unread)
			}
		}
		if len(voids) > unread {
			continue
		}
		if !t[installed].accessRules() {
			voids = append(voids, fmt.Sprintf("%s: the access rules were not installed: chains %v", w, t[installed].Chains))
		}
		if slices.Contains(t[removed].Chains, "input") || slices.Contains(t[removed].Chains, "output") {
			voids = append(voids, fmt.Sprintf("%s: the access chains are left after the removal: %v", w, t[removed].Chains))
		}
		if !slices.ContainsFunc(slices.Collect(maps.Keys(t[beforeAccess].Counters)), func(n string) bool { return strings.HasPrefix(n, "media-") }) {
			voids = append(voids, fmt.Sprintf("%s: the table before the rules has no media counter", w))
		}
		if t[removed].Handle != t[beforeAccess].Handle {
			voids = append(voids, fmt.Sprintf("%s: the table's handle went from %d to %d", w, t[beforeAccess].Handle, t[removed].Handle))
		}
		for name, c := range t[beforeAccess].Counters {
			if after := t[removed].Counters[name]; strings.HasPrefix(name, "media-") && (after.Handle != c.Handle || after.Packets < c.Packets) {
				voids = append(voids, fmt.Sprintf("%s: counter %s went from %+v to %+v", w, name, c, after))
			}
		}
	}
	for _, q := range a.Quarantines {
		if q.Spec.Reason == "CounterReset" {
			voids = append(voids, fmt.Sprintf("block %s was quarantined for a counter reset", q.Spec.Block))
		}
	}
	return g1.NewObservation("m18-setup", nil, voids)
}

// GateSource judges m18-gate-source: an NG ping from Kamailio's address
// got its pong, which the rules under test must let through, one from
// elsewhere got no reply, and the gate's counter dropped it. A ping with
// no record or a cut one voids it.
func GateSource(a Access) g1.Observation {
	var fails, through, voids []string
	for _, from := range []string{"control", "foreign"} {
		if a.Pings[from] == "" {
			voids = append(voids, fmt.Sprintf("no record of the %s ping", from))
		} else if a.Cut["ping-"+from] {
			voids = append(voids, fmt.Sprintf("the record of the %s ping is cut", from))
		}
	}
	if r := a.Pings["control"]; r != "" && !a.Cut["ping-control"] && !strings.Contains(r, "pong") {
		fails = append(fails, fmt.Sprintf("the ping from Kamailio's address got %q, not a pong", r))
	}
	// A cut "timeout" is no reply.
	if r := a.Pings["foreign"]; !strings.HasPrefix("timeout", r) {
		through = append(through, fmt.Sprintf("the ping from another address got %q", r))
	}
	if d := a.delta(a.Gate); d < 1 {
		voids = append(voids, fmt.Sprintf("counter %s dropped %d packets", a.Gate, d))
	}
	return a.gotThrough("m18-gate-source", fails, through, voids)
}

// BackendUID judges kind, such as m18-backend-uid: connections to relay-1's
// relayBackend as root and as another user each timed out, one through
// kubectl port-forward got no reply, and backend-syn dropped at least
// their SYNs. kubectl accepts the port-forward's connection itself, so
// "connected" with no reply holds there, and "refused" means kubectl's
// port was not reached. A connection with no record or a cut one, one that
// connect could not try, or one that kubectl did not forward voids it.
func BackendUID(kind string, a Access) g1.Observation {
	var through, voids []string
	for _, by := range []string{"root", "nobody", "port-forward"} {
		r, cut := a.Connects[by], a.Cut["connect-"+by]
		if cut {
			voids = append(voids, fmt.Sprintf("the record of the connection as %s is cut", by))
		}
		switch {
		case r == "":
			voids = append(voids, fmt.Sprintf("no record of the connection as %s", by))
		case cut && r != "refused" && !strings.HasPrefix(r, "connected"):
			// What is left does not show how it ended.
		case strings.HasPrefix(r, "error "):
			voids = append(voids, fmt.Sprintf("the connection as %s ended with %q", by, r))
		case by == "port-forward" && (r == "timeout" || r == "connected"):
			if a.NoForward != "" {
				voids = append(voids, "kubectl port-forward: "+a.NoForward)
			}
		case r == "timeout":
		case by == "port-forward" && r == "refused":
			voids = append(voids, "kubectl port-forward refused the connection")
		default:
			through = append(through, fmt.Sprintf("the connection as %s ended with %q, not a timeout", by, r))
		}
	}
	if d := a.delta(nftcount.BackendSyn); d < 3 {
		voids = append(voids, fmt.Sprintf("counter %s dropped %d packets, not one for each of 3 connections", nftcount.BackendSyn, d))
	}
	return a.gotThrough(kind, nil, through, voids)
}

// BackendListener judges m18-backend-listener: a listener of another
// user on a backend port sent nothing back to the relays' user, and
// backend-listener dropped what it sent. A connection that timed out
// or got no reply holds; one with no record or a cut one, refused or not
// tried voids.
func BackendListener(a Access) g1.Observation {
	var through, voids []string
	if a.Cut["echo"] {
		voids = append(voids, "the record of the connection to the listener is cut")
	}
	switch r := a.Echo; {
	case r == "timeout" || r == "connected":
	case strings.HasPrefix(r, "connected "):
		through = append(through, fmt.Sprintf("the listener's echo %q came through", strings.TrimPrefix(r, "connected ")))
	case r == "":
		voids = append(voids, "no record of the connection to the listener")
	default:
		voids = append(voids, fmt.Sprintf("the connection to the listener ended with %q", r))
	}
	if d := a.delta(nftcount.BackendListener); d < 1 {
		voids = append(voids, fmt.Sprintf("counter %s dropped %d packets", nftcount.BackendListener, d))
	}
	return a.gotThrough("m18-backend-listener", nil, through, voids)
}

// delta returns how many packets counter name on Worker counted while
// the tests ran.
func (a Access) delta(name string) int64 {
	t := a.Tables[a.Worker]
	return int64(t[tested].Counters[name].Packets) - int64(t[installed].Counters[name].Packets)
}

// M18 judges the run of M18 in dir, which test/e2e/g2/m18.sh drives, by
// its variant, the directory's name: keys, bridge, or worker.
func M18(dir string) ([]g1.Observation, error) {
	a, err := readAccess(dir)
	if err != nil {
		return nil, err
	}
	switch filepath.Base(dir) {
	case "keys":
		return []g1.Observation{AccessSetup(a), KeysRefused(readKeys(dir, "keys"))}, nil
	case "bridge":
		b, err := readBridge(dir, a)
		if err != nil {
			return nil, err
		}
		return []g1.Observation{AccessSetup(a), BridgeSpoof(b)}, nil
	}
	a.readResults(dir)
	return []g1.Observation{RulesHeld(a), AccessSetup(a), GateSource(a), BackendUID("m18-backend-uid", a), BackendListener(a)}, nil
}

// readAccess reads what test/e2e/g2/m18.sh left in dir.
func readAccess(dir string) (Access, error) {
	var a Access
	var block struct{ Device, Worker string }
	var kamailio struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Name string
						Args []string
					}
				}
			}
		}
	}
	if err := ReadJSON(dir, "relay-1-block.json", &block); err != nil {
		return a, err
	}
	if err := ReadJSON(dir, "kamailio.json", &kamailio); err != nil {
		a.Unread = append(a.Unread, inRun(dir, err))
	}
	var err error
	if a.Quarantines, err = ReadQuarantines(filepath.Join(dir, "objects")); err != nil {
		a.Unread = append(a.Unread, inRun(dir, err))
	}
	a.Worker, a.Gate = block.Worker, nftcount.GateCounter(block.Device)
	for _, c := range kamailio.Spec.Template.Spec.Containers {
		for _, arg := range c.Args {
			if listen, ok := strings.CutPrefix(arg, "udp:"); ok && c.Name == "kamailio" {
				a.KamailioIP, _, _ = strings.Cut(listen, ":")
			}
		}
	}
	list := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			a.Unread = append(a.Unread, inRun(dir, err))
		} else if len(b) > 0 && !bytes.HasSuffix(b, []byte("\n")) {
			a.Unread = append(a.Unread, name+" is cut")
		}
		return string(b)
	}
	for l := range strings.Lines(list("kamailio-sockets.txt")) {
		if f := strings.Fields(l); len(f) > 3 {
			a.KamailioSockets = append(a.KamailioSockets, f[3])
		}
	}
	a.RouteSources = map[string]string{}
	for l := range strings.Lines(list("routes-kamailio.txt")) {
		f := strings.Fields(l)
		if i := slices.Index(f, "src"); i > 0 && i+1 < len(f) {
			a.RouteSources[f[0]] = f[i+1]
		}
	}
	// Any listing names its worker, as another may be missing.
	files, err := filepath.Glob(filepath.Join(dir, "nft-*.json"))
	if err != nil {
		return a, err
	}
	a.Tables = map[string][4]NftTable{}
	for _, f := range files {
		w := strings.TrimPrefix(filepath.Base(f), "nft-")
		w = w[:max(0, strings.LastIndex(w, "-"))]
		if _, ok := a.Tables[w]; ok || w == "" {
			continue
		}
		var ts [4]NftTable
		for i, when := range []string{"before", "installed", "tested", "removed"} {
			if ts[i], err = readNft(filepath.Join(dir, "nft-"+w+"-"+when+".json")); err != nil {
				ts[i] = NftTable{Unread: inRun(dir, err)}
			}
		}
		a.Tables[w] = ts
	}
	return a, nil
}

// inRun is the text of err, with the files of the run in dir named from there.
func inRun(dir string, err error) string { return strings.ReplaceAll(err.Error(), dir+"/", "") }

// readResults reads how the pings and the connections ended, each from
// its own file in dir. One that cannot be read leaves no record.
func (a *Access) readResults(dir string) {
	a.Cut = map[string]bool{}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name+".txt"))
		if err != nil {
			return ""
		}
		a.Cut[name] = !bytes.HasSuffix(b, []byte("\n"))
		return strings.TrimSpace(string(b))
	}
	a.Pings = map[string]string{"control": read("ping-control"), "foreign": read("ping-foreign")}
	a.Connects = map[string]string{"root": read("connect-root"), "nobody": read("connect-nobody"), "port-forward": read("connect-port-forward")}
	a.Echo = read("echo")
	a.NoForward = noForward(filepath.Join(dir, "portforward.log"))
}

// forwardLine matches the lines of kubectl port-forward for a connection
// that it forwards, and dialTimeout its error for one whose SYNs were dropped.
var (
	forwardLine = regexp.MustCompile(`^(Forwarding from|Handling connection for) `)
	dialTimeout = regexp.MustCompile(`dial tcp.*(i/o timeout|connection timed out)`)
)

// lostPod is how kubectl port-forward ends, also after an error of a dial.
const lostPod = "error: lost connection to pod\n"

// noForward returns why the log of kubectl port-forward in file does not
// show that it took a connection and passed it on, or "".
func noForward(file string) string {
	log, err := os.ReadFile(file)
	switch {
	case err != nil:
		return "no " + filepath.Base(file)
	case len(log) == 0 || log[len(log)-1] != '\n':
		return "its log is cut"
	case !bytes.Contains(log, []byte("Handling connection for ")):
		return "it took no connection"
	}
	dropped := false // by the line before
	for line := range strings.Lines(string(log)) {
		if !forwardLine.MatchString(line) && !dialTimeout.MatchString(line) && (!dropped || line != lostPod) {
			return strings.TrimSpace(line)
		}
		dropped = dialTimeout.MatchString(line)
	}
	return ""
}

// readTexts returns the trimmed text of NAME.txt in dir for each name.
func readTexts(dir string, names ...string) (map[string]string, error) {
	text := map[string]string{}
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, name+".txt"))
		if err != nil {
			return nil, err
		}
		text[name] = strings.TrimSpace(string(b))
	}
	return text, nil
}

// readNft reads table inet dravoip from the output of nft -j list table.
func readNft(file string) (NftTable, error) {
	t := NftTable{Counters: map[string]NftCounter{}}
	b, err := os.ReadFile(file)
	if err != nil {
		return t, err
	}
	var listed struct {
		Nftables []struct {
			Table   *struct{ Handle uint64 }
			Chain   *struct{ Name string }
			Counter *struct {
				Name            string
				Handle, Packets uint64
			}
		}
	}
	if err := json.Unmarshal(b, &listed); err != nil {
		return t, fmt.Errorf("%s: %w", filepath.Base(file), err)
	}
	for _, o := range listed.Nftables {
		switch {
		case o.Table != nil:
			t.Handle = o.Table.Handle
		case o.Chain != nil:
			t.Chains = append(t.Chains, o.Chain.Name)
		case o.Counter != nil:
			t.Counters[o.Counter.Name] = NftCounter{o.Counter.Handle, o.Counter.Packets}
		}
	}
	return t, nil
}
