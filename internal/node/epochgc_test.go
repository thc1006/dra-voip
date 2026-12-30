//go:build linux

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

package node

import (
	"context"
	"maps"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// The RelayEpoch of the block's earlier claim goes once the block is
// granted again; those of the new claim, of another node and of another
// block stay, and a second round lists nothing.
func TestCollectEpochsAfterNextGrant(t *testing.T) {
	tn := newTestNode(t)
	const earlier = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	tn.res.objs = map[string]*v1alpha1.RelayEpoch{}
	for name, s := range map[string]v1alpha1.RelayEpochSpec{
		"re-earlier":     {Node: "worker-a", Block: testBlock, ClaimUID: earlier},
		"re-new":         {Node: "worker-a", Block: testBlock, ClaimUID: testUID},
		"re-other-node":  {Node: "worker-b", Block: testBlock, ClaimUID: earlier},
		"re-other-block": {Node: "worker-a", Block: "ep-111111111111111111111111", ClaimUID: earlier},
	} {
		tn.res.objs[name] = &v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: s}
	}
	if err := tn.CollectEpochs(context.Background()); err != nil || tn.res.lists != 0 || len(tn.res.objs) != 4 {
		t.Fatalf("before the grant: %v, %d lists, %d RelayEpochs, want none and 4", err, tn.res.lists, len(tn.res.objs))
	}
	tn.mustPrepare(t)
	for range 2 {
		if err := tn.CollectEpochs(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"re-new", "re-other-block", "re-other-node"}
	if got := slices.Sorted(maps.Keys(tn.res.objs)); !slices.Equal(got, want) || tn.res.lists != 1 {
		t.Errorf("after the grant: %v with %d lists, want %v with 1", got, tn.res.lists, want)
	}
}

// The list and each delete of a RelayEpoch last TAPI, not longer, while the
// API server does not answer them.
func TestCollectEpochsUnanswered(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.mustPrepare(t)
	earlier := v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-earlier"}, Spec: v1alpha1.RelayEpochSpec{Node: "worker-a", Block: testBlock}}
	for name, answers := range map[string]map[string]runtime.Object{
		"list":   nil,
		"delete": {"GET": &v1alpha1.RelayEpochList{Items: []v1alpha1.RelayEpoch{earlier}}},
	} {
		t.Run(name, func(t *testing.T) {
			var err error
			if tn.RelayEpochs, err = kube.NewRelayEpochs(unanswered(t, answers)); err != nil {
				t.Fatal(err)
			}
			lastsTAPI(t, func(ctx context.Context) { _ = tn.CollectEpochs(ctx) })
		})
	}
}
