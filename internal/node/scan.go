//go:build linux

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

package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// scanned are the states whose blocks ScanSockets checks; Clean checks
// those in Cleaning.
var scanned = []string{"Prepared", "Starting", "Serving", "Draining", "Cooling"}

// ScanSockets is the periodic scan of design L770 to L775. It moves to
// Quarantined each checked block that a foreign socket holds a port of.
// A live socket there is foreign unless, in Prepared, it is alone on
// gateIngress and its holder passes the caller check for the Pod that
// holds the block or, from Starting to Draining, its holders run in the
// relay's PID namespace, as RTPengine does. A socket without a holder in
// two rounds in a row is foreign too.
func (n *Node) ScanSockets(ctx context.Context) error {
	var blocks []state.NamedBlock
	var defs []endpoint.Block
	err := n.Ledger.view(func(tx *ledgerTx) error {
		all, err := tx.tx.Blocks(n.Record)
		for _, b := range all {
			if err != nil || !slices.Contains(scanned, b.State) {
				continue
			}
			var def endpoint.Block
			def, err = n.blockOf(tx.tx, b.Name)
			blocks, defs = append(blocks, b), append(defs, def)
		}
		return err
	})
	if err != nil || len(blocks) == 0 {
		return err
	}
	udp, tcp, err := n.dumps(ctx)
	if err != nil {
		return err
	}
	unowned := map[uint64]bool{}
	var errs []error
	for i, b := range blocks {
		foreign, err := n.foreign(b, defs[i], udp, tcp, unowned)
		if err == nil && foreign {
			err = n.quarantine(ctx, b.Name, b.State, "ForeignSocket")
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("scan of %s: %w", b.Name, err))
		}
	}
	n.unowned = unowned
	return errors.Join(errs...)
}

// foreign reports whether a foreign socket holds a port of block b, and
// adds the sockets without a holder to unowned.
func (n *Node) foreign(b state.NamedBlock, def endpoint.Block, udp, tcp sockdiag.Dump, unowned map[uint64]bool) (bool, error) {
	media, ok1 := sockdiag.Occupied(udp, def.LocalIP, sockdiag.UDP, def.MediaFirst, def.MediaLast).Periodic()
	gate, ok2 := sockdiag.Occupied(udp, def.GateIngress.BindIP, sockdiag.UDP, def.GateIngress.Port, def.GateIngress.Port).Periodic()
	backend, ok3 := sockdiag.Occupied(tcp, def.RelayBackend.BindIP, sockdiag.TCP, def.RelayBackend.Port, def.RelayBackend.Port).Periodic()
	if !ok1 || !ok2 || !ok3 {
		return false, errors.New("socket scan incomplete")
	}
	live := slices.Concat(media, gate, backend)
	inodes := make([]uint64, len(live))
	for i, s := range live {
		inodes[i] = s.Inode
	}
	owners, err := socketOwners(inodes)
	if err != nil {
		return false, err
	}
	n.recordSockets(b.Name, live, owners)
	var allowed func(owner) (bool, error)
	switch b.State {
	case "Cooling":
		return len(live) > 0, nil
	case "Prepared":
		if len(media)+len(backend) > 0 || len(gate) > 1 {
			return true, nil
		}
		allowed = func(o owner) (bool, error) { return n.candidate(o.pid, b.PodUID) }
	default:
		n.mu.Lock()
		relay, ok := n.relays[b.Epoch]
		n.mu.Unlock()
		// A relay rewatch found ended has no PID namespace; WatchEpochs
		// ends its epoch.
		if !ok || relay.PIDNamespace == 0 {
			return false, nil
		}
		allowed = func(o owner) (bool, error) { return o.pidNS == relay.PIDNamespace, nil }
	}
	for _, s := range live {
		known, ok := 0, true
		for _, o := range owners[s.Inode] {
			allow, err := allowed(o)
			if err != nil {
				continue // the holder ended
			}
			known, ok = known+1, ok && allow
		}
		switch {
		case !ok, known == 0 && n.unowned[s.Inode]:
			return true, nil
		case known == 0:
			unowned[s.Inode] = true
		}
	}
	return false, nil
}

// recordSockets records the live sockets on the ports of block, with the
// PID namespaces of their holders, when they differ from the last scan's.
func (n *Node) recordSockets(block string, live []sockdiag.Socket, owners map[uint64][]owner) {
	type socket struct {
		Proto  sockdiag.Proto `json:"proto"`
		Local  string         `json:"local"`
		Inode  uint64         `json:"inode"`
		PIDNSs []uint64       `json:"pidNSs"`
	}
	set := []socket{}
	for _, s := range live {
		k := socket{Proto: s.Proto, Local: s.Local.String(), Inode: s.Inode}
		for _, o := range owners[s.Inode] {
			k.PIDNSs = append(k.PIDNSs, o.pidNS)
		}
		set = append(set, k)
	}
	if n.sockets == nil {
		n.sockets = map[string]string{}
	}
	if key := fmt.Sprint(set); key != n.sockets[block] {
		n.sockets[block] = key
		_ = n.Events.Record("socket-set", map[string]any{"block": block, "sockets": set})
	}
}

// candidate reports whether process pid passes the caller check for Pod
// podUID, as the relay that bound gateIngress before AuthorizeStart does.
// It fails for a process that has ended.
func (n *Node) candidate(pid int, podUID string) (bool, error) {
	pidfd, err := proc.PidfdOpen(pid)
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(pidfd) }()
	_, err = n.Caller(pidfd, pid, podUID)
	if ce, ok := errors.AsType[*proc.CallerError](err); ok && ce.Check != proc.FailGone {
		return false, nil
	}
	return err == nil, err
}

// owner is a process that holds a socket: its host PID and the inode of
// its PID namespace.
type owner struct {
	pid   int
	pidNS uint64
}

// socketOwners returns the processes in /proc that hold each socket of
// inodes. A process that ends or cannot be read meanwhile is left out,
// so a socket may have no owner.
func socketOwners(inodes []uint64) (map[uint64][]owner, error) {
	// A scan without live sockets skips the walk of every process's fds.
	if len(inodes) == 0 {
		return nil, nil
	}
	want := map[string]uint64{}
	for _, ino := range inodes {
		want["socket:["+strconv.FormatUint(ino, 10)+"]"] = ino
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	owners := map[uint64][]owner{}
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil {
			continue
		}
		dir := "/proc/" + p.Name() + "/"
		fds, _ := os.ReadDir(dir + "fd")
		var held []uint64
		for _, fd := range fds {
			l, _ := os.Readlink(dir + "fd/" + fd.Name())
			if ino, ok := want[l]; ok && !slices.Contains(held, ino) {
				held = append(held, ino)
			}
		}
		var ns unix.Stat_t
		if len(held) == 0 || unix.Stat(dir+"ns/pid", &ns) != nil {
			continue
		}
		for _, ino := range held {
			owners[ino] = append(owners[ino], owner{pid, ns.Ino})
		}
	}
	return owners, nil
}
