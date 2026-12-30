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

package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// loadSet makes Kamailio of incarnation r.Incarnation hold set s.SetID:
// its member alone, disabled for good when s retires the set; the
// availability waits for the term check. Until Kamailio holds the set, it
// writes the rows and reloads, once for each step of writeRows; Kamailio
// refuses a reload within 10 s of the last. Without a new row it reloads at
// most once in an incarnation, as for a Kamailio that started before its
// database, and then disables the member of a retired set itself. It
// refuses a set that Kamailio lacks while connect fails for its member.
func (e *Executor) loadSet(ctx context.Context, r Record, s v1alpha1.SetAuthoritySpec) error {
	for {
		nodes, err := e.show(ctx)
		if err != nil {
			return err
		}
		notShown := shown(nodes, s)
		if notShown == nil {
			return nil
		}
		if lacks(nodes, Row{SetID: s.SetID, URL: s.Member}) {
			if err := e.connect(s.Member); err != nil {
				return fmt.Errorf("%w: member %s: %w", errRefused, s.Member, err)
			}
		}
		l, err := e.kube.SetAuthorities.List(ctx, metav1.ListOptions{})
		if err != nil {
			return err
		}
		rows, err := e.db.Rows(ctx)
		if err != nil {
			return err
		}
		if _, err := e.writeRows(ctx, r, rows, nodes, l.Items, e.unused(ctx, r)); err != nil {
			return err
		}
		if e.loaded == r.Incarnation {
			on := v1alpha1.SetAuthoritySpec{SetID: s.SetID, Member: s.Member}
			if s.Disabled && shown(nodes, on) == nil {
				return e.setAvailable(ctx, s)
			}
			return notShown
		}
		if err := e.reload(ctx, r); err != nil {
			return err
		}
	}
}

// reload has Kamailio of incarnation r.Incarnation load the set database,
// once rtpengine.show all has answered.
func (e *Executor) reload(ctx context.Context, r Record) error {
	nodes, err := e.show(ctx)
	if err != nil {
		return err
	}
	if _, err = e.ctl.Call(ctx, "rtpengine.reload"); err != nil {
		return errors.Join(err, e.connectHeld(nodes))
	}
	e.loaded = r.Incarnation
	return nil
}

// connectHeld returns errRefused if connect fails for a member of nodes,
// Kamailio's: Kamailio then refuses each reload.
func (e *Executor) connectHeld(nodes []node) error {
	for _, n := range nodes {
		if err := e.connect(n.URL); err != nil {
			return fmt.Errorf("%w: Kamailio holds member %s: %w", errRefused, n.URL, err)
		}
	}
	return nil
}

// lacks reports whether nodes, Kamailio's, have none of row.
func lacks(nodes []node, row Row) bool {
	return !slices.ContainsFunc(nodes, func(n node) bool { return n.SetID == row.SetID && n.URL == row.URL })
}

// loadWritten reloads Kamailio if it lacks a row written since its last
// reload. One such row, but not two, may wait while connect fails for a
// member that Kamailio holds: a later reload then adds one set.
func (e *Executor) loadWritten(ctx context.Context, r Record) error {
	if e.loaded == r.Incarnation {
		return nil
	}
	nodes, err := e.show(ctx)
	if err != nil {
		return err
	}
	rows, err := e.db.Rows(ctx)
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(row Row) bool { return !lacks(nodes, row) })
	if len(rows) == 0 {
		return nil
	}
	err = e.reload(ctx, r)
	if len(rows) == 1 && errors.Is(err, errRefused) {
		return nil
	}
	return err
}

// unused reports whether Kamailio of incarnation r.Incarnation has never
// opened and has no dialog, no delete to send and no sweep for deletes to
// do. A read that fails counts as a no.
func (e *Executor) unused(ctx context.Context, r Record) bool {
	if e.used != "" && e.used == r.Incarnation {
		return false
	}
	if _, opened, err := e.get(ctx, "tok", "token"); err != nil || opened {
		return false
	}
	if gate, err := e.shv(ctx, "auth_ready"); err != nil || gate != 0 {
		return false
	}
	dialogs, err := e.dialogs(ctx)
	if len(dialogs) > 0 {
		e.used = r.Incarnation
	}
	if err != nil || len(dialogs) > 0 {
		return false
	}
	// The sweep adds deletes until it is done.
	if swept, err := e.shv(ctx, "swept"); err != nil || swept != 1 {
		return false
	}
	deletes, err := e.dump(ctx, "dels")
	for _, v := range deletes {
		// The low three bits are 3 for a delete that is done and 4 for one
		// given up.
		if s := v.Int % 8; s != 3 && s != 4 {
			return false
		}
	}
	return err == nil
}

// connectUDP connects a UDP socket to member, udp:IPV4:PORT, as Kamailio
// does, which has the executor's network. It sends nothing.
func connectUDP(member string) error {
	addr, ok := strings.CutPrefix(member, "udp:")
	a, err := netip.ParseAddrPort(addr)
	if !ok || err != nil || !a.Addr().Is4() {
		return errors.New("its URL is not udp:IPV4:PORT")
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return os.NewSyscallError("socket", err)
	}
	defer func() { _ = unix.Close(fd) }()
	// net.Dial would set SO_BROADCAST and connect to a broadcast address.
	return os.NewSyscallError("connect", unix.Connect(fd, &unix.SockaddrInet4{Addr: a.Addr().As4(), Port: int(a.Port())}))
}

// writeRows adds to old, the rows of the set database, the one of each
// SetAuthority of list and of each available set without one, unless the
// set has another row, which dropRows removes first, or Kamailio, which
// holds nodes, lacks the set and connect fails for its member. Of the rows
// that Kamailio lacks it adds all, as for an unused Kamailio, or without
// all, or while connect fails for a member of nodes, one, an available
// set's if it can, and the next only once a reload loaded that. It
// disables each row but those of the members that r makes available and
// whose relay is not silent, so that Kamailio loads every set. A disabled
// row stays so until its relay answers and Kamailio has enabled the member:
// it tells Reenable to enable that. It reports whether a row waits for a
// reload.
func (e *Executor) writeRows(ctx context.Context, r Record, old []Row, nodes []node, list []v1alpha1.SetAuthority, all bool) (bool, error) {
	rows := slices.Clone(old)
	e.rows = slices.Clone(old)
	for i := range rows {
		rows[i].Disabled = false
	}
	add := func(row Row) {
		if !slices.ContainsFunc(rows, func(o Row) bool { return o.SetID == row.SetID }) {
			rows = append(rows, row)
		}
	}
	retired := map[Row]bool{}
	for _, sa := range list {
		row := Row{SetID: sa.Spec.SetID, URL: sa.Spec.Member}
		retired[row] = sa.Spec.Disabled
		add(row)
	}
	for id := range r.Sets {
		if url := applied(r, id).Member; available(r, id, url) {
			add(Row{SetID: id, URL: url})
		}
	}
	for i, row := range rows {
		// The record, not the API, says which sets are available: a spec
		// may be an older leader's.
		h := e.relays[row.URL]
		stays := i < len(old) && old[i].Disabled && (!h.answers() || !slices.ContainsFunc(nodes, func(n node) bool { return n.Row == row }))
		rows[i].Disabled = retired[row] || !available(r, row.SetID, row.URL) || h.silent() || stays
	}
	// An available set may have calls.
	slices.SortStableFunc(rows[len(old):], func(a, b Row) int {
		switch {
		case a.Disabled == b.Disabled:
			return 0
		case b.Disabled:
			return -1
		}
		return 1
	})
	all = all && e.connectHeld(nodes) == nil
	lacked := func(row Row) bool { return lacks(nodes, row) }
	// A row that a reload did not load, as of a bad port, holds up no other.
	waits := (e.loaded == "" || e.loaded != r.Incarnation) && slices.ContainsFunc(old, lacked)
	for i, row := range rows {
		if slices.Contains(old, row) {
			continue
		}
		if i >= len(old) && lacked(row) {
			if waits && !all || e.connect(row.URL) != nil {
				continue
			}
			waits = true
		}
		if i >= len(old) {
			e.loaded = ""
		}
		if err := e.db.Put(ctx, row); err != nil {
			return waits, err
		}
		if i < len(old) {
			e.rows[i] = row
		} else {
			e.rows = append(e.rows, row)
		}
	}
	return waits, nil
}

// dropRows removes each row of rows, the set database's, that no
// SetAuthority of list has the set and member of, if the last call missed
// it too, and reloads Kamailio, which then has the member no more. nodes
// is what Kamailio lists: it may still have a member whose row is gone.
// The row of an available set stays while no SetAuthority has its set, so
// that its calls go on, but the set is no candidate any more. Unless every
// row is removed and written it does not reload. It reports whether it
// tried to.
func (e *Executor) dropRows(ctx context.Context, r Record, missed map[Row]bool, rows []Row, nodes []node, list []v1alpha1.SetAuthority) (bool, error) {
	if r.TermBehind {
		return false, nil
	}
	rows = slices.Clone(rows)
	for _, n := range nodes {
		rows = append(rows, n.Row)
	}
	listed, ids := map[Row]bool{}, map[int32]bool{}
	for _, sa := range list {
		listed[Row{SetID: sa.Spec.SetID, URL: sa.Spec.Member}], ids[sa.Spec.SetID] = true, true
	}
	var gone, drop []Row
	e.unlisted = map[Row]bool{}
	for _, row := range rows {
		row.Disabled = false
		if listed[row] || e.unlisted[row] {
			continue
		}
		e.unlisted[row] = true
		if missed[row] {
			gone = append(gone, row)
		}
	}
	if len(gone) == 0 {
		return false, nil
	}
	// After a restore of the API server's data, the list may lack sets.
	ct, err := e.kube.ControlTerms.Get(ctx, e.kube.Term)
	if err != nil || r.behind(ct) {
		return false, err
	}
	var stays error
	for _, row := range gone {
		keep := !ids[row.SetID] && available(r, row.SetID, row.URL)
		if applied(r, row.SetID).Member == row.URL {
			if err := e.forget(ctx, &r, row.SetID, keep); err != nil {
				return false, errors.Join(stays, err)
			}
		}
		if keep {
			stays = errors.Join(stays, fmt.Errorf("set %d is available and has no SetAuthority", row.SetID))
			continue
		}
		drop = append(drop, row)
	}
	if len(drop) == 0 {
		return false, stays
	}
	for _, row := range drop {
		err = errors.Join(err, e.db.Delete(ctx, row))
	}
	// A set ID may have a new member, whose row waited for this.
	if err == nil {
		rows, err = e.db.Rows(ctx)
	}
	if err == nil {
		_, err = e.writeRows(ctx, r, rows, nodes, list, e.unused(ctx, r))
	}
	if err != nil {
		return false, errors.Join(stays, err)
	}
	return true, errors.Join(stays, e.reload(ctx, r))
}

// unlistedSets returns the available sets that no SetAuthority has, for the
// record that replaces r: those that r makes available or, when the record
// is lost, those whose member Kamailio has enabled. dropRows keeps their
// members.
func (e *Executor) unlistedSets(ctx context.Context, r Record) (map[int32]Applied, error) {
	l, err := e.allSets(ctx)
	if err != nil {
		return nil, err
	}
	members := map[int32]string{}
	for id := range r.Sets {
		if url := applied(r, id).Member; available(r, id, url) {
			members[id] = url
		}
	}
	if e.lost != nil {
		nodes, err := e.show(ctx)
		if err != nil {
			return nil, err
		}
		for _, n := range nodes {
			if !n.Disabled {
				members[n.SetID] = n.URL
			}
		}
	}
	for _, sa := range l.Items {
		delete(members, sa.Spec.SetID)
	}
	sets := map[int32]Applied{}
	for id, url := range members {
		c, err := json.Marshal(v1alpha1.SetAuthoritySpec{SetID: id, Member: url, Available: true})
		if err != nil {
			return nil, err
		}
		sets[id] = Applied{Content: string(c)}
	}
	return sets, nil
}

// applied returns the state the executor applied to set id.
func applied(r Record, id int32) v1alpha1.SetAuthoritySpec {
	var s v1alpha1.SetAuthoritySpec
	_ = json.Unmarshal([]byte(r.Sets[id].Content), &s)
	return s
}

// forget takes set id out of the candidates, and unless it stays removes
// its state and its end of calls from the record, which the set's next
// SetAuthority must not take over. The record keeps the relay in Past.
func (e *Executor) forget(ctx context.Context, r *Record, id int32, stays bool) error {
	old, prev := r.Sets[id], applied(*r, id)
	if old.Candidate || old.Pending {
		if err := e.withdraw(ctx, r, id, old, prev); err != nil {
			return err
		}
	}
	if stays {
		return nil
	}
	r.retire(id)
	delete(r.Sets, id)
	delete(r.Ends, id)
	return e.save(*r)
}

// available reports whether the state the executor applied to set id, at
// a term it was fenced to, makes member available.
func available(r Record, id int32, member string) bool {
	s := applied(r, id)
	return s.Available && !s.Disabled && s.Member == member
}

// setAvailable disables the member of set s for good unless s makes it
// available, and enables it otherwise, if its relay answers a ping: else
// it leaves that to Reenable, for which it disables the row. writeRows
// enables the row. rtpengine.enable changes every node of the URL, so a URL
// that another set lists is an error.
func (e *Executor) setAvailable(ctx context.Context, s v1alpha1.SetAuthoritySpec) error {
	off := s.Disabled || !s.Available
	// state returns whether Kamailio disables the member, and the other
	// sets that list it.
	state := func() (bool, []int32, error) {
		rows, err := e.show(ctx)
		var mine bool
		var others []int32
		for _, r := range rows {
			switch {
			case r.URL != s.Member:
			case r.SetID == s.SetID:
				mine = r.Disabled
			default:
				others = append(others, r.SetID)
			}
		}
		return mine, others, err
	}
	d, others, err := state()
	if err != nil || d == off {
		return err
	}
	if len(others) > 0 {
		return fmt.Errorf("member %s is in sets %v too", s.Member, others)
	}
	enable := 0
	if !off {
		enable = 1
		if e.relays[s.Member].silent() || e.ping(ctx, s.Member) != nil {
			return e.db.Put(ctx, Row{SetID: s.SetID, URL: s.Member, Disabled: true})
		}
		e.relays[s.Member] = heard{answered: true}
	}
	if _, err := e.ctl.Call(ctx, "rtpengine.enable", s.Member, enable); err != nil {
		return err
	}
	if d, _, err = state(); err != nil || d == off {
		return err
	}
	return fmt.Errorf("%w: the member is disabled %t after rtpengine.enable %d", errRefused, d, enable)
}

// node is a node that rtpengine.show all lists: its row, and whether
// Kamailio sends it commands, which it does not while it disables the
// node for good or for a while.
type node struct {
	Row
	Active bool
}

// show returns every node that rtpengine.show all lists.
func (e *Executor) show(ctx context.Context) ([]node, error) {
	vals, err := e.ctl.Call(ctx, "rtpengine.show", "all")
	if err != nil {
		return nil, err
	}
	nodes := make([]node, 0, len(vals))
	for _, v := range vals {
		nodes = append(nodes, node{Row: Row{SetID: member(v, "set").Int, URL: member(v, "url").Str, Disabled: member(v, "disabled").Int != 0},
			Active: member(v, "active").Int != 0})
	}
	return nodes, nil
}

// shown checks that nodes, which rtpengine.show all lists, have one node of
// set s.SetID, its member, disabled for good when s retires the set.
func shown(nodes []node, s v1alpha1.SetAuthoritySpec) error {
	var got []Row
	for _, n := range nodes {
		if n.SetID == s.SetID {
			got = append(got, n.Row)
		}
	}
	if len(got) != 1 || got[0].URL != s.Member || s.Disabled && !got[0].Disabled {
		return fmt.Errorf("%w: rtpengine.show all lists %+v of the set, want %s alone, disabled %t", errRefused, got, s.Member, s.Disabled)
	}
	return nil
}
