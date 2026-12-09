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
	"errors"
	"math"
	"net/netip"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/pjlog"
)

// logClock bounds the offset of a UA's log clock from the capture's: the
// offset is at least lo and below hi. pjsua logs a message it sends before
// the capture sees it and one it receives after, and cuts the time to the
// ms, so each sent message gives a least offset and each received one a
// bound above it. Only messages to or from sip that were logged once and
// captured once count.
func logClock(msgs []pjlog.SIP, udps []capture.UDP, sip netip.AddrPort) (lo, hi time.Duration, err error) {
	type key struct {
		sent bool
		text string
	}
	logged, captured := map[key][]time.Time{}, map[key][]time.Time{}
	for _, m := range msgs {
		k := key{m.Sent, m.Text}
		logged[k] = append(logged[k], m.At)
	}
	for _, u := range udps {
		if u.Src != sip && u.Dst != sip {
			continue
		}
		k := key{u.Src == sip, strings.ReplaceAll(string(u.Payload), "\r\n", "\n")}
		captured[k] = append(captured[k], u.At)
	}
	lo, hi = math.MinInt64, math.MaxInt64
	for k, at := range logged {
		c := captured[k]
		if len(at) != 1 || len(c) != 1 {
			continue
		}
		if d := at[0].Sub(c[0]); k.sent {
			lo = max(lo, d)
		} else {
			hi = min(hi, d+time.Millisecond)
		}
	}
	if lo == math.MinInt64 || hi == math.MaxInt64 {
		return 0, 0, errors.New("no SIP message sent and none received in both the log and the capture")
	}
	return lo, hi, nil
}
