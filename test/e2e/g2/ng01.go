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
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/offline"
)

// ng01Commands are the commands of M01's call that NG01 follows from
// Kamailio through the gate to RTPengine.
var ng01Commands = []string{"offer", "answer", "delete"}

// ngCheck is the outcome of one NG01 judgment: it fails with err, or
// voids with void.
type ngCheck struct {
	id        string
	err, void error
}

// kamailioRequests returns the NG requests for call callID that Kamailio,
// at kamailio, sent to the gate at gate in udps, once each: Kamailio
// sends a request again under the same cookie.
func kamailioRequests(udps []capture.UDP, kamailio netip.Addr, gate netip.AddrPort, callID string) ([]ngstream.Message, error) {
	var reqs []ngstream.Message
	for _, u := range udps {
		if u.Src.Addr() != kamailio || u.Dst != gate {
			continue
		}
		cookie, rest, _ := bytes.Cut(u.Payload, []byte(" "))
		v, next, err := offline.DecodeBencode(rest, 0)
		d, ok := v.(map[string]any)
		if err != nil || !ok || next != len(rest) {
			return nil, fmt.Errorf("the datagram from %v to %v at %s is not an NG request", u.Src, u.Dst, u.At.Format("15:04:05.000"))
		}
		if d["call-id"] == callID && !slices.ContainsFunc(reqs, func(m ngstream.Message) bool { return m.Cookie == string(cookie) }) {
			reqs = append(reqs, ngstream.Message{At: u.At, Cookie: string(cookie), Value: d})
		}
	}
	return reqs, nil
}

// forwarded judges ng01-offer, ng01-answer and ng01-delete: each request
// of reqs, Kamailio's for the call, must be in exactly one message of
// sent, what the gate sent RTPengine, without its dra-* keys and
// otherwise equal. A command Kamailio did not send voids its judgment.
// The notes list the messages of sent that are no request of reqs.
func forwarded(reqs, sent []ngstream.Message) (checks []ngCheck, notes []string) {
	matched := make([]bool, len(sent))
	for _, cmd := range ng01Commands {
		c := ngCheck{id: "ng01-" + cmd}
		var errs []error
		for _, r := range reqs {
			if r.Value["command"] != cmd {
				continue
			}
			want := map[string]any{}
			for k, v := range r.Value {
				if !strings.HasPrefix(k, "dra-") {
					want[k] = v
				}
			}
			n := 0
			for i, m := range sent {
				if reflect.DeepEqual(m.Value, want) {
					n, matched[i] = n+1, true
				}
			}
			if n != 1 {
				errs = append(errs, fmt.Errorf("the %s from Kamailio under cookie %s reached RTPengine %d times, want once", cmd, r.Cookie, n))
			}
		}
		c.err = errors.Join(errs...)
		if !slices.ContainsFunc(reqs, func(r ngstream.Message) bool { return r.Value["command"] == cmd }) {
			c.void = fmt.Errorf("no %s from Kamailio for the call", cmd)
		}
		checks = append(checks, c)
	}
	for i, m := range sent {
		if !matched[i] {
			notes = append(notes, fmt.Sprintf("%s %v under cookie %s, not Kamailio's", m.At.Format("15:04:05.000"), m.Value["command"], m.Cookie))
		}
	}
	return checks, notes
}

// draKeys returns an error naming each message of dirs that has a dra-*
// key, which the gate must never send on or get back.
func draKeys(dirs []ngstream.Direction) error {
	var errs []error
	for _, d := range dirs {
		for _, m := range d.Messages {
			for _, k := range slices.Sorted(maps.Keys(m.Value)) {
				if strings.HasPrefix(k, "dra-") {
					errs = append(errs, fmt.Errorf("%v to %v under cookie %s has %s", d.Src, d.Dst, m.Cookie, k))
				}
			}
		}
	}
	return errors.Join(errs...)
}
