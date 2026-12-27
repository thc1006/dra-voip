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
	"cmp"
	"net/netip"
	"strconv"
)

// userAgent is the User-Agent of the scripted UA's requests.
const userAgent = "dra-voip-sipua"

// A firstInvite is an initial INVITE from user at addr to the Request-URI
// to, sent through the outbound proxy.
type firstInvite struct {
	user, domain        string // of its URI; without a domain, addr's IP
	addr, proxy         netip.AddrPort
	to                  string
	callID, tag, branch string
	cseq                int
	sdp                 string
}

// msg is i with the headers pjsua 2.18 sends with --use-timer=0, in its
// order, so that Kamailio routes it as it routes pjsua's. Like pjsua's
// outbound proxy, its Route leaves out port 5060.
func (i firstInvite) msg() Msg {
	proxy := i.proxy.String()
	if i.proxy.Port() == 5060 {
		proxy = i.proxy.Addr().String()
	}
	return Msg{Start: "INVITE " + i.to + " SIP/2.0", Body: i.sdp, Hdrs: [][2]string{
		{"via", "SIP/2.0/UDP " + i.addr.String() + ";rport;branch=" + i.branch},
		{"max-forwards", "70"},
		{"from", "sip:" + i.user + "@" + cmp.Or(i.domain, i.addr.Addr().String()) + ";tag=" + i.tag},
		{"to", i.to},
		{"contact", "<sip:" + i.user + "@" + i.addr.String() + ";ob>"},
		{"call-id", i.callID},
		{"cseq", strconv.Itoa(i.cseq) + " INVITE"},
		{"route", "<sip:" + proxy + ";lr>"},
		{"allow", "PRACK, INVITE, ACK, BYE, CANCEL, UPDATE, INFO, SUBSCRIBE, NOTIFY, REFER, MESSAGE, OPTIONS"},
		{"supported", "replaces, 100rel, norefersub"},
		{"user-agent", userAgent},
	}}
}
