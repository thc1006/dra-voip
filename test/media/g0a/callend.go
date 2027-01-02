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

// follow reads a capture that is still being written, each part once,
// until see is done with it. The close of ended, the capture's end, ends
// it with an error once the capture is read to its end.
func follow(ctx context.Context, pcap string, ended <-chan struct{}, timeout time.Duration, see func([]capture.UDP) bool) error {
	f := capture.NewFollower(pcap)
	return poll(ctx, timeout, func(context.Context) (bool, error) {
		// Checked before the read, which then takes the capture's last bytes.
		stopped := false
		select {
		case <-ended:
			stopped = true
		default:
		}
		udps, _, err := readNext(f)
		switch {
		case errors.Is(err, capture.ErrNoDataYet):
		case err != nil:
			return false, err
		case see(udps):
			return true, nil
		}
		if stopped {
			return false, errCaptureEnded
		}
		return false, nil
	})
}

// WaitCallEnd follows a capture that is still being written until caller
// receives the 200 for its BYE: a response with the Call-ID of the caller's
// answered call, or of its last so far, and the CSeq of a BYE the caller
// was seen to send. pjsua's log is not flushed during the call, so the
// capture is what shows the end. A first 401 or 407 does not end the wait:
// the caller's next INVITE of the call then takes the first one's place.
// Any other final response of 300 or more to the call's INVITE, with no
// later call yet, ends the wait early with an error, and so does the close
// of ended, the capture's end, once the capture is read to its end. It
// returns the capture time of the 200.
func WaitCallEnd(ctx context.Context, pcap string, caller netip.AddrPort, ended <-chan struct{}, timeout time.Duration) (time.Time, error) {
	return waitBye(ctx, pcap, caller, ended, timeout, false)
}

// WaitCalleeBye is WaitCallEnd of a call that the callee is to end: caller's
// 200 to a BYE of its answered call ends the wait too.
func WaitCalleeBye(ctx context.Context, pcap string, caller netip.AddrPort, ended <-chan struct{}, timeout time.Duration) (time.Time, error) {
	return waitBye(ctx, pcap, caller, ended, timeout, true)
}

func waitBye(ctx context.Context, pcap string, caller netip.AddrPort, ended <-chan struct{}, timeout time.Duration, callee bool) (time.Time, error) {
	var end time.Time
	var rejected, challenged error
	var callID string
	var inviteCSeq uint32
	var answered, retried bool
	byes := map[uint32]bool{}
	err := follow(ctx, pcap, ended, timeout, func(udps []capture.UDP) bool {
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
			case sent && m.Method == "INVITE" && m.CallID != callID && !answered:
				callID, inviteCSeq = m.CallID, m.CSeqNum
				rejected, challenged, retried = nil, nil, false
			case callID == "" || m.CallID != callID:
			case sent && m.Method == "INVITE" && challenged != nil && m.CSeqNum > inviteCSeq:
				inviteCSeq, challenged, retried = m.CSeqNum, nil, true
			case sent && m.Method == "BYE":
				byes[m.CSeqNum] = true
			case callee && u.Src == caller && m.CSeqMethod == "BYE" && m.Status == 200:
				end = u.At
				return true
			case u.Dst != caller || m.IsRequest:
			case m.CSeqMethod == "BYE" && byes[m.CSeqNum] && m.Status == 200:
				end = u.At
				return true
			case m.CSeqMethod == "INVITE" && m.Status/100 == 2:
				answered = true
			case m.CSeqMethod == "INVITE" && m.CSeqNum == inviteCSeq && m.Status >= 300:
				err := fmt.Errorf("%s: the INVITE got %d", caller, m.Status)
				if !retried && (m.Status == 401 || m.Status == 407) {
					challenged = err
				} else {
					rejected = err
				}
			}
		}
		return rejected != nil
	})
	if err != nil {
		return time.Time{}, errors.Join(fmt.Errorf("%s got no 200 for the BYE: %w", caller, err), challenged)
	}
	if rejected != nil {
		return time.Time{}, rejected
	}
	return end, nil
}

// WaitConnect follows a capture as WaitCallEnd does until callee receives
// the ACK for the 2xx of the INVITE of the last call it was sent so far:
// the call connects on the callee's side then. An ACK for its final
// response of 300 or more connects nothing. It returns the capture time of
// the ACK.
func WaitConnect(ctx context.Context, pcap string, callee netip.AddrPort, ended <-chan struct{}, timeout time.Duration) (time.Time, error) {
	var at time.Time
	var callID string
	var cseq uint32
	var refused bool
	err := follow(ctx, pcap, ended, timeout, func(udps []capture.UDP) bool {
		for _, u := range udps {
			m, err := sipmsg.Parse(u.Payload)
			switch {
			case err != nil:
			case u.Src == callee && m.CallID == callID && m.CSeqMethod == "INVITE" && m.Status >= 300:
				refused = true
			case u.Dst != callee || !m.IsRequest:
			case m.Method == "INVITE" && m.CallID != callID:
				callID, cseq, refused = m.CallID, m.CSeqNum, false
			case m.Method == "ACK" && callID != "" && m.CallID == callID && m.CSeqNum == cseq && !refused:
				at = u.At
				return true
			}
		}
		return false
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("%s got no ACK: %w", callee, err)
	}
	return at, nil
}
