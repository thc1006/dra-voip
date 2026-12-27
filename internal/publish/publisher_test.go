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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"
	"k8s.io/dynamic-resource-allocation/resourceslice"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

var _ Plugin = (*kubeletplugin.Helper)(nil)

var discard = events.New(io.Discard, "", 0, func() (int64, int64) { return 0, 0 })

type fakePlugin struct {
	ctx       context.Context
	uid       types.UID
	mu        sync.Mutex // for a Publish in another goroutine
	published []resourceslice.DriverResources
	stopped   bool
	err       error         // returned by PublishResources
	wait      chan struct{} // PublishResources waits until it is closed
}

func (f *fakePlugin) PublishResources(_ context.Context, r resourceslice.DriverResources) error {
	if f.err != nil {
		return f.err
	}
	if f.wait != nil {
		<-f.wait
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.published = append(f.published, r)
	return nil
}

func (f *fakePlugin) publications() []resourceslice.DriverResources {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.published)
}

func (f *fakePlugin) Stop() { f.stopped = true }

func TestNodeUIDChangeRestartsPublisher(t *testing.T) {
	var started []*fakePlugin
	fail := true
	p := NewPublisher(t.Context(), node, discard, func(_ context.Context, uid types.UID) (Plugin, error) {
		if fail {
			fail = false
			return nil, errors.New("kubelet not there")
		}
		started = append(started, &fakePlugin{uid: uid})
		return started[len(started)-1], nil
	})
	entries := []Entry{entry(t, 0, "Available")}
	if err := p.Publish(t.Context(), "uid-1", entries); err == nil {
		t.Fatal("published without a plugin")
	}
	for _, uid := range []types.UID{"uid-1", "uid-1", "uid-2"} {
		if err := p.Publish(t.Context(), uid, entries); err != nil {
			t.Fatal(err)
		}
	}
	var uids []types.UID
	for _, f := range started {
		uids = append(uids, f.uid)
	}
	if want := []types.UID{"uid-1", "uid-2"}; !slices.Equal(uids, want) {
		t.Fatalf("started plugins for %q, want %q", uids, want)
	}
	if f := started[0]; !f.stopped || len(f.published) != 2 {
		t.Errorf("plugin for uid-1: stopped %v, published %d times; want true, 2", f.stopped, len(f.published))
	}
	if f := started[1]; f.stopped || len(f.published) != 1 {
		t.Errorf("plugin for uid-2: stopped %v, published %d times; want false, 1", f.stopped, len(f.published))
	}
	fail = true
	if err := p.Publish(t.Context(), "uid-3", entries); err == nil {
		t.Fatal("published for uid-3 without a plugin")
	}
	if got := readyz(p); !started[1].stopped || got != http.StatusServiceUnavailable {
		t.Errorf("uid-3's plugin failed to start: uid-2's stopped %v, /readyz %d; want true, 503", started[1].stopped, got)
	}
}

func TestReadyzAfterFirstPublish(t *testing.T) {
	fail := true
	plugin := &fakePlugin{err: errors.New("no NodeName was set to publish resources")}
	p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) {
		if fail {
			return nil, errors.New("kubelet not there")
		}
		return plugin, nil
	})
	if got := readyz(p); got != http.StatusServiceUnavailable {
		t.Errorf("before publishing: /readyz %d, want 503", got)
	}
	_ = p.Publish(t.Context(), "uid-1", nil)
	if got := readyz(p); got != http.StatusServiceUnavailable {
		t.Errorf("after a failed start: /readyz %d, want 503", got)
	}
	fail = false
	if err := p.Publish(t.Context(), "uid-1", nil); err == nil {
		t.Fatal("PublishResources failed, Publish did not")
	}
	if got := readyz(p); got != http.StatusServiceUnavailable {
		t.Errorf("after a failed PublishResources: /readyz %d, want 503", got)
	}
	plugin.err = nil
	if err := p.Publish(t.Context(), "uid-1", nil); err != nil {
		t.Fatal(err)
	}
	if got := readyz(p); got != http.StatusServiceUnavailable {
		t.Errorf("after publishing, no slice seen: /readyz %d, want 503", got)
	}
	p.check(t.Context(), published(nil, 1), NewNodeEvents(fake.NewClientset().CoreV1(), node))
	if got := readyz(p); got != http.StatusOK {
		t.Errorf("after publishing, the slices seen: /readyz %d, want 200", got)
	}
}

func TestReadyzAddr(t *testing.T) {
	for _, l := range endpoint.NodeHostListeners(node) {
		if l.Name == "dra-voip-node /readyz" && l.Transport == "TCP" && netip.AddrPortFrom(l.BindIP, l.Port) == ReadyzAddr {
			return
		}
	}
	t.Errorf("ReadyzAddr %v, want the /readyz listener in %v", ReadyzAddr, endpoint.NodeHostListeners(node))
}

// TestPluginOutlivesPublishCall starts the plugin in a Publish whose ctx
// then ends, as a gRPC request's does.
func TestPluginOutlivesPublishCall(t *testing.T) {
	proc, stop := context.WithCancel(t.Context())
	var started []*fakePlugin
	p := NewPublisher(proc, node, discard, func(ctx context.Context, uid types.UID) (Plugin, error) {
		started = append(started, &fakePlugin{ctx: ctx, uid: uid})
		return started[len(started)-1], nil
	})
	entries := []Entry{entry(t, 0, "Available")}
	call, end := context.WithCancel(t.Context())
	if err := p.Publish(call, "uid-1", entries); err != nil {
		t.Fatal(err)
	}
	end()
	if err := p.Publish(t.Context(), "uid-1", entries); err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 {
		t.Fatalf("%d plugins started, want 1", len(started))
	}
	p.check(t.Context(), published(entries, 1), NewNodeEvents(fake.NewClientset().CoreV1(), node))
	if started[0].ctx.Err() != nil {
		t.Error("plugin stopped with the ctx of the Publish that started it")
	}
	if got := readyz(p); got != http.StatusOK {
		t.Errorf("after the call's ctx ended: /readyz %d, want 200", got)
	}
	stop()
	if started[0].ctx.Err() == nil {
		t.Error("plugin still running after the node process's ctx ended")
	}
	if got := readyz(p); got != http.StatusServiceUnavailable {
		t.Errorf("after the node process's ctx ended: /readyz %d, want 503", got)
	}
	if err := p.Publish(t.Context(), "uid-1", entries); err == nil || len(started) != 1 {
		t.Errorf("Publish after the node process's ctx ended: %v and %d plugins started, want an error and 1", err, len(started))
	}
}

// TestRecordPublications publishes an Available and a Cooling block, and
// publishes them again: each call to PublishResources records their taints.
func TestRecordPublications(t *testing.T) {
	var log bytes.Buffer
	a, b := entry(t, 0, "Available"), entry(t, 1, "Cooling")
	p := NewPublisher(t.Context(), node, events.New(&log, "", 0, func() (int64, int64) { return 0, 0 }),
		func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
	for range 2 {
		if err := p.Publish(t.Context(), "uid-1", []Entry{a, b}); err != nil {
			t.Fatal(err)
		}
	}
	want, _ := json.Marshal(map[string]any{"devices": map[string]string{a.Name: "", b.Name: "dra.voip/state=Cooling:NoSchedule"}})
	if got := recorded(t, log.String(), "publish-resources"); !slices.Equal(got, []string{string(want), string(want)}) {
		t.Errorf("publish-resources events %q, want %s twice", got, want)
	}
}

// TestAgainAfterFailedPublish asks for a republication whose Publish
// fails: the request stays for the next Publish.
func TestAgainAfterFailedPublish(t *testing.T) {
	plugin := &fakePlugin{}
	p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return plugin, nil })
	entries := []Entry{entry(t, 0, "Prepared")}
	if err := p.Publish(t.Context(), "uid-1", entries); err != nil {
		t.Fatal(err)
	}
	p.republish()
	plugin.err = errors.New("controller not started")
	if err := p.Publish(t.Context(), "uid-1", entries); err == nil {
		t.Fatal("Publish with a failing plugin: no error")
	}
	if !p.Again() {
		t.Error("after a failed Publish: Again false, want true")
	}
	plugin.err = nil
	if err := p.Publish(t.Context(), "uid-1", entries); err != nil {
		t.Fatal(err)
	}
	if p.Again() {
		t.Error("after Publish: Again true, want false")
	}
}

// recorded returns the data of the events of kind in log.
func recorded(t *testing.T, log, kind string) []string {
	t.Helper()
	var out []string
	for line := range strings.Lines(log) {
		var e events.Event
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, events.Prefix)), &e); err != nil {
			t.Fatalf("event line %q: %v", line, err)
		}
		if e.Kind == kind {
			out = append(out, string(e.Data))
		}
	}
	return out
}

// readyz is the status dra-voip-node's /readyz has with p.
func readyz(p *Publisher) int {
	if p.Unready() != "" {
		return http.StatusServiceUnavailable
	}
	return http.StatusOK
}
