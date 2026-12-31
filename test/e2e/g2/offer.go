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
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
)

// Offered returns an error unless records, of the journal that
// dra-voip-node keeps under a relay's Claim UID, end with the seal of
// epoch and hold the initial offer of call callID with RTPengine's ok
// reply in time. A gate journals only requests whose dra-* keys carry
// its own Claim UID and epoch, so this shows that Kamailio sent the
// call's offer to that relay under them. An epoch of "" is an error.
func Offered(records []journal.Record, epoch, callID string) error {
	if epoch == "" {
		return errors.New("no epoch to compare the journal's seal with")
	}
	if err := sealed(records, epoch); err != nil {
		return err
	}
	return OfferedUnsealed(records, callID)
}

// sealed returns an error unless records end with the seal of epoch, or
// with any seal if epoch is "".
func sealed(records []journal.Record, epoch string) error {
	if n := len(records); n == 0 || records[n-1].Kind != journal.Seal || epoch != "" && records[n-1].ID != epoch {
		return fmt.Errorf("the journal does not end with the seal of epoch %s", cmp.Or(epoch, "(unknown)"))
	}
	return nil
}

// offerErrs is what keeps records from showing what Offered wants, or
// OfferedUnsealed if stopped. cut is why records are not the whole journal,
// if so: an unseenError, unless the journal itself is at fault. An epoch or
// a callID of "" is not known.
func offerErrs(records []journal.Record, cut error, epoch, callID string, stopped bool) []error {
	ended := ReadToEnd(records, cut)
	var errs []error
	if !stopped {
		errs = append(errs, cut)
		if ended {
			errs = append(errs, sealed(records, epoch))
		}
	}
	if callID == "" {
		return errs
	}
	err := OfferedUnsealed(records, callID)
	if !LacksRecord(err) || ended {
		return append(errs, err)
	}
	if stopped {
		errs = append(errs, cut)
	}
	return errs
}

// noRecordError is why a journal lacks a record that Offered looks for.
type noRecordError struct{ error }

// LacksRecord reports whether err, of OfferedUnsealed, may come from a
// journal that was cut, and not from what one of its records shows.
func LacksRecord(err error) bool {
	_, ok := errors.AsType[noRecordError](err)
	return ok
}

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
