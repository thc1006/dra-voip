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
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
)

// Offered returns an error unless records, of the journal that
// dra-voip-node keeps under a relay's Claim UID, end with the seal of
// epoch and hold the initial offer of call callID with RTPengine's ok
// reply in time. A gate journals only requests whose dra-* keys carry
// its own Claim UID and epoch, so this shows that Kamailio sent the
// call's offer to that relay under them.
func Offered(records []journal.Record, epoch, callID string) error {
	if n := len(records); n == 0 || records[n-1].Kind != journal.Seal || records[n-1].ID != epoch {
		return fmt.Errorf("the journal does not end with the seal of epoch %s", epoch)
	}
	return OfferedUnsealed(records, callID)
}

// noRecordError is why a journal lacks a record that Offered looks for.
type noRecordError struct{ error }

// OfferedUnsealed is Offered for a journal that is not sealed yet.
func OfferedUnsealed(records []journal.Record, callID string) error {
	i := slices.IndexFunc(records, func(r journal.Record) bool { return r.Kind == journal.Request && r.CallID == callID })
	if i < 0 {
		return noRecordError{fmt.Errorf("the journal has no request of call %s", callID)}
	}
	offer := records[i]
	// An offer after the answer, as in a re-INVITE, has the to-tag.
	if offer.ToTag != "" {
		return fmt.Errorf("the first request of call %s has to-tag %q, so it is no initial offer", callID, offer.ToTag)
	}
	for _, r := range records[i+1:] {
		switch {
		case r.ID != offer.ID || r.CallID != callID:
		case r.Kind == journal.Unknown:
			return fmt.Errorf("RTPengine's reply to the offer of call %s came after the gate's deadline", callID)
		case r.Kind == journal.Reply && r.Result != "ok":
			return fmt.Errorf("RTPengine answered the offer of call %s with %q", callID, r.Result)
		case r.Kind == journal.Reply:
			return nil
		}
	}
	return noRecordError{fmt.Errorf("the journal has no reply to the offer of call %s", callID)}
}
