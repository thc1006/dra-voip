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

package publish

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"
	"k8s.io/dynamic-resource-allocation/resourceslice"
)

var _ Plugin = (*kubeletplugin.Helper)(nil)

type fakePlugin struct {
	uid       types.UID
	published []resourceslice.DriverResources
	stopped   bool
}

func (f *fakePlugin) PublishResources(_ context.Context, r resourceslice.DriverResources) error {
	f.published = append(f.published, r)
	return nil
}

func (f *fakePlugin) Stop() { f.stopped = true }

func TestNodeUIDChangeRestartsPublisher(t *testing.T) {
	var started []*fakePlugin
	fail := true
	p := &Publisher{Node: node, Start: func(_ context.Context, uid types.UID) (Plugin, error) {
		if fail {
			fail = false
			return nil, errors.New("kubelet not there")
		}
		started = append(started, &fakePlugin{uid: uid})
		return started[len(started)-1], nil
	}}
	entries := []Entry{entry(t, 0, "Available")}
	if err := p.Publish(t.Context(), "uid-1", entries); err == nil {
		t.Fatal("published without a plugin")
	}
	for _, uid := range []types.UID{"uid-1", "uid-1", "uid-2"} {
		if err := p.Publish(t.Context(), uid, entries); err != nil {
			t.Fatal(err)
		}
	}
	if len(started) != 2 || started[0].uid != "uid-1" || started[1].uid != "uid-2" {
		t.Fatalf("started %+v", started)
	}
	if !started[0].stopped || started[1].stopped || len(started[0].published) != 2 || len(started[1].published) != 1 {
		t.Errorf("first plugin %+v, second %+v", started[0], started[1])
	}
}
