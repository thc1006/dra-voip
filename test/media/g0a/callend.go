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
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

var errCaptureEnded = errors.New("the capture ended before it")

// readNext reads what the follower has not read yet; a seam for tests that
// count the reads.
var readNext = (*capture.Follower).Read

// WaitCallEnd follows a capture that is still being written until caller
// receives the 200 for its BYE: a response with the Call-ID of the caller's
// first INVITE and the CSeq of a BYE the caller was seen to send. pjsua's
// log is not flushed during the call, so the capture is what shows the end.
// A final response of 300 or more to that INVITE ends the wait early with
// an error, and so does the close of ended, the capture's end, once the
// capture is read to its end. It returns the capture time of the 200.
func WaitCallEnd(ctx context.Context, pcap string, caller netip.AddrPort, ended <-chan struct{}, timeout time.Duration) (time.Time, error) {
	f := capture.NewFollower(pcap)
	var end time.Time
	var rejected error
	var callID string
	var inviteCSeq uint32
	byes := map[uint32]bool{}
	err := poll(ctx, timeout, func(context.Context) (bool, error) {
		// Checked before the read, which then takes the capture's last bytes.
		stopped := false
		select {
		case <-ended:
			stopped = true
		default:
		}
		udps, _, err := readNext(f)
		if errors.Is(err, capture.ErrNoDataYet) {
			if stopped {
				return false, errCaptureEnded
			}
			return false, nil
		}
		if err != nil {
			return false, err
		}
		for _, u := range udps {
			if u.Src != caller && u.Dst != caller {
				continue
			}
			m, err := sipmsg.Parse(u.Payload)
			if err != nil {
				continue
			}
			sent := u.Src == caller && m.IsRequest
			switch {
			case sent && m.Method == "INVITE" && callID == "":
				callID, inviteCSeq = m.CallID, m.CSeqNum
			case callID == "" || m.CallID != callID:
			case sent && m.Method == "BYE":
				byes[m.CSeqNum] = true
			case u.Dst != caller || m.IsRequest:
			case m.CSeqMethod == "BYE" && byes[m.CSeqNum] && m.Status == 200:
				end = u.At
				return true, nil
			case m.CSeqMethod == "INVITE" && m.CSeqNum == inviteCSeq && m.Status >= 300:
				rejected = fmt.Errorf("%s: the INVITE got %d", caller, m.Status)
				return true, nil
			}
		}
		if stopped {
			return false, errCaptureEnded
		}
		return false, nil
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("%s got no 200 for the BYE: %w", caller, err)
	}
	if rejected != nil {
		return time.Time{}, rejected
	}
	return end, nil
}
