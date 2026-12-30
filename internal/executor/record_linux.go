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

package executor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Record is the executor's local record: the term it committed to and the
// UID of that ControlTerm, Kamailio's lifecycle token, and what it applied
// to each set by set ID. Counted lists the sets whose admission counters
// it created in this incarnation of Kamailio. Closed says that Kamailio
// stays closed until each set is applied in this incarnation. TermBehind
// says that the ControlTerm was behind Term, at BehindTerm, which keeps
// Kamailio closed. A record started anew commits to no term until the
// ControlTerm's passes FenceAbove, the one it read then. A record with
// Lost holds only LostTerm and TermUID, the ControlTerm's term and UID
// when the executor found its record lost, Unmarked and OldNonce. OldNonce
// is the nonce of the recovery request that the ControlTerm held when
// TermBehind or Lost began. Ends holds the last end of calls of each set.
// Past holds, by relayOf, the relay that a set had before its next one or
// before it left Sets, unless it was Unregistered. Unmarked holds those that
// left Past, or that a loss found, until their RelayEpoch needs no mark.
// Acked says that the ControlTerm got the fenceAck of Term.
type Record struct {
	Term        int64             `json:"term"`
	TermUID     types.UID         `json:"termUID,omitempty"`
	Acked       bool              `json:"acked,omitzero"`
	Incarnation string            `json:"incarnation"`
	Sets        map[int32]Applied `json:"sets"`
	Counted     []int32           `json:"counted,omitempty"`
	Closed      bool              `json:"closed,omitzero"`
	TermBehind  bool              `json:"termBehind,omitzero"`
	BehindTerm  int64             `json:"behindTerm,omitzero"`
	FenceAbove  int64             `json:"fenceAbove,omitzero"`
	Lost        bool              `json:"lost,omitzero"`
	LostTerm    int64             `json:"lostTerm,omitzero"`
	OldNonce    string            `json:"oldNonce,omitempty"`
	Ends        map[int32]End     `json:"ends,omitempty"`
	Past        map[int32]string  `json:"past,omitempty"`
	Unmarked    []string          `json:"unmarked,omitempty"`
}

// behind reports whether ct is behind the committed term: its term is
// lower, or not higher while it is another ControlTerm or lacks the fenceAck
// written for that term. A record without a UID, as an older executor wrote
// it, takes any ControlTerm whose term is not lower.
func (r *Record) behind(ct *v1alpha1.ControlTerm) bool {
	if ct.Spec.Term != r.Term {
		return ct.Spec.Term < r.Term
	}
	return r.TermUID != "" && ct.UID != r.TermUID || r.Acked && ct.Status.FenceAck.Term < r.Term
}

// at reports whether ct is the ControlTerm of the committed term, at it.
func (r *Record) at(ct *v1alpha1.ControlTerm) bool {
	return ct.Spec.Term == r.Term && ct.UID == r.TermUID
}

// Applied is the term, revision and content the executor applied to a set,
// and whether the set is a candidate, which a withdrawal ends without a
// change of the content. Pending marks an intent: Kamailio may or may not
// hold it yet. Unregistered says the set's tuple was never a candidate, so
// had no call, and its RelayEpoch may not be registered. UID is that of the
// SetAuthority.
type Applied struct {
	UID          types.UID `json:"uid,omitempty"`
	Term         int64     `json:"term"`
	Revision     int64     `json:"revision"`
	Content      string    `json:"content"`
	Candidate    bool      `json:"candidate,omitzero"`
	Pending      bool      `json:"pending,omitzero"`
	Unregistered bool      `json:"unregistered,omitzero"`
}

// relayOf names the relay of s in Past.
func relayOf(s v1alpha1.SetAuthoritySpec) string { return s.ClaimUID + ":" + s.Epoch }

// relayOfEpoch names the relay of re as relayOf does.
func relayOfEpoch(re *v1alpha1.RelayEpoch) string {
	return relayOf(v1alpha1.SetAuthoritySpec{ClaimUID: re.Spec.ClaimUID, Epoch: re.Spec.Epoch})
}

// had reports whether r has relay, which set id left, in Past or Unmarked.
func (r *Record) had(id int32, relay string) bool {
	return r.Past[id] == relay || slices.Contains(r.Unmarked, relay)
}

// hasRelay reports whether r has the relay of re, as one that its set left
// or as a set's that is not Unregistered.
func (r *Record) hasRelay(re *v1alpha1.RelayEpoch) bool {
	id, relay := re.Spec.SetID, relayOfEpoch(re)
	return r.had(id, relay) || relayOf(applied(*r, id)) == relay && !r.Sets[id].Unregistered
}

// retire keeps the relay of set id in Past, before the set takes another
// or leaves Sets, unless it is Unregistered. The one there goes to Unmarked.
func (r *Record) retire(id int32) {
	s := applied(*r, id)
	if s.ClaimUID == "" || r.Sets[id].Unregistered {
		return
	}
	if r.Past == nil {
		r.Past = map[int32]string{}
	}
	if last := r.Past[id]; last != "" && last != relayOf(s) {
		r.Unmarked = append(r.Unmarked, last)
	}
	r.Past[id] = relayOf(s)
}

// relays returns each relay that a set of r had, once it retired those that
// the sets still have.
func (r *Record) relays() []string {
	for id := range r.Sets {
		r.retire(id)
	}
	return slices.AppendSeq(r.Unmarked, maps.Values(r.Past))
}

// ErrRecordLost means the record is missing or does not decode; stay closed while Kamailio's token remains.
var ErrRecordLost = errors.New("the executor's local record is lost")

const recordFile = "state.json"

// Load reads the record, under the executor's lock.
func (e *Executor) Load() (Record, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.load()
}

// load removes the temporary files of a save that a crash cut short, if it
// can, and reads the record, with a fenceAck that it does not say yet.
func (e *Executor) load() (Record, error) {
	// The pattern is valid, so Glob returns no error.
	tmps, _ := filepath.Glob(filepath.Join(e.dir, recordFile+".*.tmp"))
	for _, name := range tmps {
		_ = os.Remove(name)
	}
	r, err := ReadRecord(e.dir)
	if e.acked != 0 && r.Term == e.acked && r.TermUID == e.ackedUID {
		r.Acked = true
	}
	return r, err
}

// ReadRecord reads the record in dir without the executor's lock, as a
// probe does: a save replaces the file whole. An error other than
// ErrRecordLost says nothing about the record.
func ReadRecord(dir string) (Record, error) {
	var r Record
	b, err := os.ReadFile(filepath.Join(dir, recordFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Record{}, err
	}
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil {
		return Record{}, fmt.Errorf("%w: %w", ErrRecordLost, err)
	}
	return r, nil
}

// save writes r through a temporary file, fsync, rename and an fsync of
// the directory, so that a crash leaves the old record or the new one.
// It panics unless the caller holds the executor's lock.
func (e *Executor) save(r Record) error {
	if e.mu.TryLock() {
		e.mu.Unlock()
		panic("executor: the record is written without the executor's lock")
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(e.dir, recordFile+".*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	// An older chart's executor reads the record as another user.
	err = errors.Join(err, f.Chmod(0o644), f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(e.dir, recordFile))
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	d, err := os.Open(e.dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
