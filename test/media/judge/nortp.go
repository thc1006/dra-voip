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

package judge

import (
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/test/media/rtp"
)

// SendErrorPeriod is how often pjsua logs "Error sending RTP" when every
// send fails: once per 51 failures (stream.c L71), 20 ms apart.
const SendErrorPeriod = 51 * 20 * time.Millisecond

// NoRTPSender judges that the sender of a direction with no RTP at the
// receiver kept sending from the connect to the first BYE, call. sent are
// the packets the sender's capture point saw sent to the SDP's address:
// with any, every whole 100 ms of call must hold one. With none, the
// address could not be sent to, and errs, the times of the sender's
// "Error sending RTP" lines in stdout, must come at most 1020 ms plus tol
// apart, counting from the connect and to the BYE; one line is not
// enough. Short of that, the injection is invalid.
func NoRTPSender(d Direction, call Interval, sent []rtp.Packet, capture string, errs []time.Time, stdout string, tol time.Duration) Judgment {
	j := Judgment{Direction: d, Kind: SenderEvidence, Result: Holds, EvidenceFrom: call.From, EvidenceTo: call.To}
	if len(sent) > 0 {
		j.Evidence = []string{capture}
		if from, ok := silentSlice(call.From, call.To, sent); ok {
			j.Result = InjectionInvalid
			j.Reasons = []string{ObservationSenderEvidence.Reason("no packet from the sender in the 100 ms from " + from.Format("15:04:05.000"))}
		}
		return j
	}
	j.Evidence = []string{stdout}
	var why string
	if len(errs) < 2 {
		why = fmt.Sprintf("%d lines of Error sending RTP", len(errs))
	}
	ends := append([]time.Time{call.From}, errs...)
	ends = append(ends, call.To)
	for i := 1; i < len(ends) && why == ""; i++ {
		if gap := ends[i].Sub(ends[i-1]); gap > SendErrorPeriod+tol {
			why = fmt.Sprintf("%v from %s with no Error sending RTP, at most %v", gap, ends[i-1].Format("15:04:05.000"), SendErrorPeriod+tol)
		}
	}
	if why != "" {
		j.Result, j.Reasons = InjectionInvalid, []string{ToleranceSendErrorInterval.Reason(why)}
	}
	return j
}
