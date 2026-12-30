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

package sipua

import (
	"slices"
	"strconv"
	"strings"
)

// A dialog is one UA's side of a call leg (RFC 3261 section 12): requests
// it builds go to the remote target over the route set.
type dialog struct {
	callID  string
	local   string   // our From or To value, with our tag
	remote  string   // the peer's, with its tag
	target  string   // the peer's Contact URI
	route   []string // the route set, in the order requests carry it
	cseq    int      // the CSeq number of our last request
	rcseq   int      // the CSeq number of the peer's last INVITE
	via     string   // our Via, without its parameters
	contact string
	auth    [][2]string // the INVITE's credentials, for the ACK of its 2xx
}

// uacDialog is the dialog that the 2xx resp to the INVITE inv sets up at
// the caller.
func uacDialog(inv, resp Msg) *dialog {
	n, _ := strconv.Atoi(strings.Fields(inv.Get("cseq"))[0])
	d := &dialog{callID: inv.Get("call-id"), local: inv.Get("from"), remote: resp.Get("to"),
		target: uri(resp.Get("contact")), route: routes(resp), cseq: n, contact: inv.Get("contact")}
	d.via, _, _ = strings.Cut(inv.Get("via"), ";")
	slices.Reverse(d.route)
	for _, h := range inv.Hdrs {
		if slices.Contains(credentials, h[0]) {
			d.auth = append(d.auth, h)
		}
	}
	return d
}

// uasDialog is the dialog that answering the INVITE inv with To tag tag
// and Contact contact sets up at the callee, whose Via is via.
func uasDialog(inv Msg, tag, contact, via string) *dialog {
	return &dialog{callID: inv.Get("call-id"), local: inv.Get("to") + ";tag=" + tag, remote: inv.Get("from"),
		target: uri(inv.Get("contact")), route: routes(inv), via: via, contact: contact}
}

// request is a new request of method in d with the next CSeq number and
// top Via branch br.
func (d *dialog) request(method, br string) Msg {
	d.cseq++
	return d.build(method, br, d.cseq)
}

// ack is the ACK of a 2xx to d's INVITE with CSeq number n: a transaction
// of its own (RFC 3261 section 13.2.2.4).
func (d *dialog) ack(n int, br string) Msg {
	m := d.build("ACK", br, n)
	m.Hdrs = append(m.Hdrs, d.auth...)
	return m
}

func (d *dialog) build(method, br string, n int) Msg {
	m := Msg{Start: method + " " + d.target + " SIP/2.0", Hdrs: [][2]string{{"via", d.via + ";rport;branch=" + br}, {"max-forwards", "70"}}}
	for _, r := range d.route {
		m.Hdrs = append(m.Hdrs, [2]string{"route", r})
	}
	m.Hdrs = append(m.Hdrs, [2]string{"from", d.local}, [2]string{"to", d.remote}, [2]string{"call-id", d.callID},
		[2]string{"cseq", strconv.Itoa(n) + " " + method})
	if method == "INVITE" {
		m.Hdrs = append(m.Hdrs, [2]string{"contact", d.contact})
	}
	return m
}

// cancel is the CANCEL of the pending INVITE or re-INVITE req.
func cancel(req Msg) Msg { return sameTxn(req, "CANCEL", req.Get("to")) }

// routes lists m's Record-Route entries in order.
func routes(m Msg) []string {
	var r []string
	for _, v := range m.All("record-route") {
		for e := range strings.SplitSeq(v, ",") {
			r = append(r, strings.TrimSpace(e))
		}
	}
	return r
}

// uri is the URI of a name-addr or addr-spec header value.
func uri(v string) string {
	if _, rest, ok := strings.Cut(v, "<"); ok {
		u, _, _ := strings.Cut(rest, ">")
		return u
	}
	u, _, _ := strings.Cut(strings.TrimSpace(v), ";")
	return u
}
