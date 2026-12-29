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

package plan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Sets reads and writes SetAuthorities; *kube.SetAuthorities is one.
type Sets interface {
	Get(ctx context.Context, name string) (*v1alpha1.SetAuthority, error)
	Create(ctx context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error)
	Update(ctx context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error)
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.SetAuthorityList, error)
}

// ErrNotRetired is DisableSet's error until the node reports the block Retired.
var ErrNotRetired = errors.New("its node has not reported it Retired yet")

// ackWait bounds the wait for the Kamailio executor's acknowledgements,
// with setWait more for each set of add-block: each may need a reload, and
// the executor's ticks of 1 s try one 10 s after the last. ackPoll is the
// time between two reads.
const (
	ackWait = 2 * time.Minute
	setWait = 12 * time.Second
	ackPoll = time.Second
)

// member is the URL of the only member of block e's set: its gate.
func member(e v1alpha1.BlockEntry) string {
	return fmt.Sprintf("udp:%s:%d", e.GateIngress.BindIP, e.GateIngress.Port)
}

func setName(id int32) string { return "set-" + strconv.Itoa(int(id)) }

// NewSet returns the SetAuthority of block e's set as add-block creates
// it: the inventory's set id and member, at revision 1.
func NewSet(e v1alpha1.BlockEntry) *v1alpha1.SetAuthority {
	return &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: setName(e.KamailioSetID)},
		Spec: v1alpha1.SetAuthoritySpec{SetID: e.KamailioSetID, Member: member(e), Revision: 1}}
}

// addSets creates the SetAuthority of each block's set that has none, with
// the inventory's set id and member, and waits until the Kamailio executor
// acknowledges each set it created or never read back Matched. Without
// sets, as with witness source none, it does nothing.
func addSets(ctx context.Context, sets Sets, blocks []v1alpha1.BlockEntry) error {
	if sets == nil {
		return nil
	}
	all, err := sets.List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("SetAuthorities: %w", err)
	}
	revs := map[string]int64{}
	for _, e := range blocks {
		name := setName(e.KamailioSetID)
		// The executor refuses a member that is in two sets.
		if i := slices.IndexFunc(all.Items, func(o v1alpha1.SetAuthority) bool {
			return o.Name != name && o.Spec.Member == member(e)
		}); i >= 0 {
			return fmt.Errorf("block %s's member %s is in %s already", e.Name, member(e), all.Items[i].Name)
		}
		sa, err := sets.Get(ctx, name)
		created := errors.Is(kubeError(err), ErrNotFound)
		if created {
			sa, err = sets.Create(ctx, NewSet(e))
		}
		switch {
		case err != nil:
			return fmt.Errorf("%s: %w", name, err)
		case sa.Spec.Member != member(e):
			return fmt.Errorf("%s has member %s, not block %s's %s", name, sa.Spec.Member, e.Name, member(e))
		case sa.Spec.Disabled && !e.Retired:
			return fmt.Errorf("%s of block %s is retired", name, e.Name)
		}
		// Kamailio has loaded a set it acknowledged; voip-controller's
		// later writes to it are not add-block's to wait for.
		if created || sa.Status.ReadBack != "Matched" {
			revs[name] = sa.Spec.Revision
		}
	}
	ctx, cancel := context.WithTimeout(ctx, ackWait+time.Duration(len(revs))*setWait)
	defer cancel()
	for _, e := range blocks {
		name := setName(e.KamailioSetID)
		if rev, ok := revs[name]; ok {
			if err := waitAck(ctx, sets, name, rev); err != nil {
				return err
			}
		}
	}
	return nil
}

// Acks returns the SetAuthority of the set of each block the plan out
// gives record name, in the plan's order.
func Acks(ctx context.Context, sets Sets, out *Output, name string) ([]*v1alpha1.SetAuthority, error) {
	i := slices.IndexFunc(out.Records, func(r OutputRecord) bool { return r.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("the plan has no record %s", name)
	}
	var acks []*v1alpha1.SetAuthority
	for _, e := range out.Records[i].Blocks {
		sa, err := sets.Get(ctx, setName(e.KamailioSetID))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", setName(e.KamailioSetID), err)
		}
		acks = append(acks, sa)
	}
	return acks, nil
}

// DisableSet disables the set of block of record name once the record's
// status lists the block retired, and waits until the Kamailio executor
// acknowledges it. It reports whether the set was enabled before.
func DisableSet(ctx context.Context, c Client, sets Sets, name, block string) (bool, error) {
	r, err := c.Get(ctx, name)
	if err != nil {
		return false, fmt.Errorf("%s: %w", name, err)
	}
	i := slices.IndexFunc(r.Blocks, func(e v1alpha1.BlockEntry) bool { return e.Name == block })
	if i < 0 {
		return false, fmt.Errorf("%s has no block %s", name, block)
	}
	if _, ok := r.RetiredClean[block]; !ok {
		return false, fmt.Errorf("block %s of %s: %w", block, name, ErrNotRetired)
	}
	e := r.Blocks[i]
	set := setName(e.KamailioSetID)
	var sa *v1alpha1.SetAuthority
	var did bool
	for {
		sa, err = sets.Get(ctx, set)
		switch {
		case err != nil:
			return false, fmt.Errorf("%s: %w", set, err)
		case sa.Spec.Member != member(e):
			return false, fmt.Errorf("%s has member %s, not block %s's %s", set, sa.Spec.Member, block, member(e))
		}
		did = !sa.Spec.Disabled
		if !did {
			break
		}
		sa.Spec.Disabled = true
		sa.Spec.Revision++
		_, err = sets.Update(ctx, sa)
		// On a conflict, as with voip-controller's writes, read it again.
		if !errors.Is(kubeError(err), ErrConflict) {
			break
		}
	}
	if err != nil {
		return false, fmt.Errorf("%s: %w", set, err)
	}
	ctx, cancel := context.WithTimeout(ctx, ackWait)
	defer cancel()
	return did, waitAck(ctx, sets, set, sa.Spec.Revision)
}

// waitAck waits until the Kamailio executor acknowledges revision rev of
// set name, or a later one, with Kamailio's read-back Matched. A failed
// read is tried again, unless the set is gone.
func waitAck(ctx context.Context, sets Sets, name string, rev int64) error {
	var s v1alpha1.SetAuthorityStatus
	for {
		sa, err := sets.Get(ctx, name)
		switch {
		case errors.Is(kubeError(err), ErrNotFound):
			return fmt.Errorf("%s: %w", name, err)
		case err == nil:
			s = sa.Status
			if s.Revision >= rev && s.ReadBack == "Matched" {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			// A read cut off by the end of the wait says nothing new.
			if err != nil && !errors.Is(err, ctx.Err()) {
				return fmt.Errorf("%s: no acknowledgement of revision %d from the Kamailio executor, the last read failed: %w", name, rev, err)
			}
			return fmt.Errorf("%s: no acknowledgement of revision %d from the Kamailio executor, which wrote revision %d read back %q: %w",
				name, rev, s.Revision, s.ReadBack, ctx.Err())
		case <-time.After(ackPoll):
		}
	}
}
