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
}

// ackWait bounds the wait for the Kamailio executor's acknowledgements,
// which follow its writes to the set database and a reload; reloads are
// at least 10 s apart. ackPoll is the time between two reads.
const (
	ackWait = 2 * time.Minute
	ackPoll = time.Second
)

// member is the URL of the only member of block e's set: its gate.
func member(e v1alpha1.BlockEntry) string {
	return fmt.Sprintf("udp:%s:%d", e.GateIngress.BindIP, e.GateIngress.Port)
}

func setName(id int32) string { return "set-" + strconv.Itoa(int(id)) }

// addSets creates the SetAuthority of each block's set that has none, with
// the inventory's set id and member, and waits until the Kamailio executor
// acknowledges each. Without sets, as with witness source none, it does
// nothing.
func addSets(ctx context.Context, sets Sets, blocks []v1alpha1.BlockEntry) error {
	if sets == nil {
		return nil
	}
	revs := map[string]int64{}
	for _, e := range blocks {
		name := setName(e.KamailioSetID)
		sa, err := sets.Get(ctx, name)
		if errors.Is(kubeError(err), ErrNotFound) {
			sa, err = sets.Create(ctx, &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: name},
				Spec: v1alpha1.SetAuthoritySpec{SetID: e.KamailioSetID, Member: member(e), Revision: 1}})
		}
		switch {
		case err != nil:
			return fmt.Errorf("%s: %w", name, err)
		case sa.Spec.Member != member(e):
			return fmt.Errorf("%s has member %s, not block %s's %s", name, sa.Spec.Member, e.Name, member(e))
		case sa.Spec.Disabled && !e.Retired:
			return fmt.Errorf("%s of block %s is retired", name, e.Name)
		}
		revs[name] = sa.Spec.Revision
	}
	ctx, cancel := context.WithTimeout(ctx, ackWait)
	defer cancel()
	for _, e := range blocks {
		name := setName(e.KamailioSetID)
		if err := waitAck(ctx, sets, name, revs[name]); err != nil {
			return err
		}
	}
	return nil
}

// waitAck waits until the Kamailio executor acknowledges revision rev of
// set name, or a later one, with Kamailio's read-back Matched.
func waitAck(ctx context.Context, sets Sets, name string, rev int64) error {
	for {
		sa, err := sets.Get(ctx, name)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		s := sa.Status
		if s.Revision >= rev && s.ReadBack == "Matched" {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: no acknowledgement of revision %d from the Kamailio executor, which wrote revision %d read back %q: %w",
				name, rev, s.Revision, s.ReadBack, ctx.Err())
		case <-time.After(ackPoll):
		}
	}
}
