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
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// Offer is an INVITE transaction that CheckDialog expects: the UA that
// sends it and the direction its SDP offers.
type Offer struct {
	FromCallee bool
	Dir        string
}

// answerDir is the direction that answers an offered one (RFC 3264
// section 6.1).
var answerDir = map[string]string{"sendrecv": "sendrecv", "sendonly": "recvonly", "recvonly": "sendonly", "inactive": "inactive"}

// dialog is a call's SIP messages through one proxy, the dialog's tags (the
// From tag of the caller's INVITE and the To tag of the callee's answer),
// and the last SDP each hop has carried.
type dialog struct {
	call                  []SIPPacket
	caller, proxy, callee netip.AddrPort
	callerTag, calleeTag  string
	sdps                  map[[2]netip.AddrPort]lastSDP
}

// lastSDP is the version and body of the last SDP on a hop.
type lastSDP struct {
	version uint64
	body    []byte
}

// txKey names a request of the dialog by its sender and CSeq number. A
// proxy keeps the CSeq (RFC 3261 table 2), so both hops carry it, while the
// Via branch differs between hops.
type txKey struct {
	byCallee bool
	cseq     uint32
}

// inviteTx is an INVITE transaction; err says what is wrong with its CSeq.
type inviteTx struct {
	txKey
	err error
}

// CheckDialog judges the INVITE transactions of the call that starts with
// the caller's first INVITE to the proxy. It makes one check for each of
// offers, in the order the INVITEs reach the proxy, and one that fails on
// any other INVITE transaction. The first is the caller's INVITE, the
// others re-INVITEs such as a hold and a resume. Each goes from its sender
// through the proxy to the other UA with the dialog's tags and the
// sender's next CSeq number, and gets a 2xx that the sender ACKs on both
// hops; a refused one fails its check. Its SDP offers the Offer's Dir, the
// 2xx answers that offer, and each SDP on a hop takes the next version or
// repeats the last one.
func CheckDialog(udps []capture.UDP, caller, proxy, callee netip.AddrPort, offers []Offer) []Check {
	checks := make([]Check, len(offers)+1)
	for i := range offers {
		checks[i].Name = fmt.Sprintf("sip invite %d", i+1)
	}
	checks[len(offers)].Name = "sip no other invite transaction"
	invite := callerInvite(udps, caller, proxy)
	if invite == nil {
		for i := range checks {
			checks[i].Err = fmt.Errorf("no INVITE from %s to %s", caller, proxy)
		}
		return checks
	}
	call, unparsedErr := CallMessages(udps, proxy.Port(), func(id string) bool { return id == invite.m.CallID })
	d := dialog{call: call, caller: caller, proxy: proxy, callee: callee, callerTag: invite.m.FromTag,
		sdps: map[[2]netip.AddrPort]lastSDP{}}
	if p := d.find(callee, proxy, invite.m.CSeqNum, "INVITE", false); p != nil {
		d.calleeTag = p.m.ToTag
	}
	txs := d.txs()
	for i, o := range offers {
		if i >= len(txs) {
			checks[i].Err = fmt.Errorf("only %d INVITE transactions", len(txs))
			continue
		}
		checks[i].Err = d.check(txs[i], o, i == 0)
	}
	txs = txs[:min(len(txs), len(offers))]
	checks[len(offers)].Err = errors.Join(d.other(txs), unparsedErr)
	return checks
}

// txs returns the INVITE transactions in the order their INVITE reached
// the proxy from a UA. A UA numbers each request one up from its last (RFC
// 3261 section 12.2.1.1); an ACK or CANCEL takes the number of the request
// before it.
func (d *dialog) txs() []inviteTx {
	var txs []inviteTx
	seen := map[txKey]bool{}
	last := map[bool]uint32{}
	for _, p := range d.call {
		m := p.m
		if !m.IsRequest || p.dst != d.proxy || p.src != d.caller && p.src != d.callee {
			continue
		}
		k := txKey{p.src == d.callee, m.CSeqNum}
		if seen[k] {
			continue
		}
		seen[k] = true
		prev, ok := last[k.byCallee]
		last[k.byCallee] = k.cseq
		if m.Method != "INVITE" {
			continue
		}
		tx := inviteTx{txKey: k}
		if ok && k.cseq != prev+1 {
			tx.err = fmt.Errorf("CSeq %d INVITE follows CSeq %d of the same UA", k.cseq, prev)
		}
		txs = append(txs, tx)
	}
	return txs
}

// check judges tx, which o describes; initial marks the caller's INVITE,
// which has no To tag yet.
func (d *dialog) check(tx inviteTx, o Offer, initial bool) error {
	s, r, sTag, rTag := d.caller, d.callee, d.callerTag, d.calleeTag
	if tx.byCallee {
		s, r, sTag, rTag = r, s, rTag, sTag
	}
	errs := []error{tx.err}
	if initial && (sTag == "" || rTag == "") {
		errs = append(errs, fmt.Errorf("dialog has From tag %q and To tag %q, want both", sTag, rTag))
	}
	if tx.byCallee != o.FromCallee {
		errs = append(errs, fmt.Errorf("CSeq %d INVITE comes from %s", tx.cseq, s))
	}
	// get returns tx's message from src to dst, and an error unless it is
	// there with the tags of tx's request.
	get := func(src, dst netip.AddrPort, method string, request bool) (*SIPPacket, error) {
		what, to := method, rTag
		if !request {
			what = "final response"
		}
		if initial && request && method == "INVITE" {
			to = ""
		}
		p := d.find(src, dst, tx.cseq, method, request)
		switch {
		case p == nil:
			return nil, fmt.Errorf("no %s from %s to %s for CSeq %d", what, src, dst, tx.cseq)
		case p.m.FromTag != sTag || p.m.ToTag != to:
			return p, fmt.Errorf("%s from %s to %s has tags %q and %q, want %q and %q", what, src, dst,
				p.m.FromTag, p.m.ToTag, sTag, to)
		}
		return p, nil
	}
	up, upErr := get(s, d.proxy, "INVITE", true)
	final, finalErr := get(d.proxy, s, "INVITE", false)
	_, ackErr := get(s, d.proxy, "ACK", true)
	down, downErr := get(d.proxy, r, "INVITE", true)
	errs = append(errs, upErr, finalErr, ackErr, d.sdp(up, o.Dir))
	if final != nil && final.m.Status >= 300 {
		// When the receiver refused it, the offer went over its hop too.
		if down != nil {
			errs = append(errs, downErr, d.sdp(down, o.Dir))
		}
		return errors.Join(append(errs, fmt.Errorf("CSeq %d INVITE refused with %d", tx.cseq, final.m.Status))...)
	}
	answer, answerErr := get(r, d.proxy, "INVITE", false)
	_, ackDownErr := get(d.proxy, r, "ACK", true)
	return errors.Join(append(errs, downErr, answerErr, ackDownErr, d.sdp(down, o.Dir),
		d.sdp(answer, answerDir[o.Dir]), d.sdp(final, answerDir[o.Dir]))...)
}

// sdp checks that p's SDP asks for direction dir. On its hop it repeats the
// last SDP whole or takes the next version, also after a refused offer (RFC
// 3264 section 8, RFC 6337 section 5.2.5).
func (d *dialog) sdp(p *SIPPacket, dir string) error {
	if p == nil {
		return nil
	}
	what := fmt.Sprintf("SDP from %s to %s for CSeq %d", p.src, p.dst, p.m.CSeqNum)
	s, err := AudioSDP(p.m)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if s.Audio.Dir != dir {
		err = fmt.Errorf("%s has a=%s, want a=%s", what, s.Audio.Dir, dir)
	}
	hop := [2]netip.AddrPort{p.src, p.dst}
	last, ok := d.sdps[hop]
	d.sdps[hop] = lastSDP{s.Version, p.m.Body}
	if !ok {
		return err
	}
	switch {
	case s.Version == last.version && !bytes.Equal(p.m.Body, last.body):
		err = errors.Join(err, fmt.Errorf("%s repeats version %d with another body", what, s.Version))
	case s.Version != last.version && s.Version != last.version+1:
		err = errors.Join(err, fmt.Errorf("%s has version %d after %d", what, s.Version, last.version))
	}
	return err
}

// find returns the first request with CSeq n and method from src to dst,
// or the first final response with them.
func (d *dialog) find(src, dst netip.AddrPort, n uint32, method string, request bool) *SIPPacket {
	for i := range d.call {
		p := &d.call[i]
		m := p.m
		if p.on(src, dst) && m.CSeqNum == n && m.CSeqMethod == method && m.IsRequest == request && (request || m.Status >= 200) {
			return p
		}
	}
	return nil
}

// other reports a message of an INVITE transaction not in txs.
func (d *dialog) other(txs []inviteTx) error {
	for _, p := range d.call {
		m := p.m
		if m.CSeqMethod != "INVITE" {
			continue
		}
		byCallee := p.src == d.callee || p.dst == d.caller
		if !m.IsRequest {
			byCallee = p.dst == d.callee || p.src == d.caller
		}
		k := txKey{byCallee, m.CSeqNum}
		if !slices.ContainsFunc(txs, func(tx inviteTx) bool { return tx.txKey == k }) {
			return fmt.Errorf("another INVITE transaction, CSeq %d, from %s to %s", m.CSeqNum, p.src, p.dst)
		}
	}
	return nil
}
