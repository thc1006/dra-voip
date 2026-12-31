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

package g1

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// runFiles reads the files that a variant on kind saved in dir. The first
// error stays in err, and all reads after it return nothing.
type runFiles struct {
	dir string
	err error
}

func (f *runFiles) read(path string) []byte {
	if f.err != nil {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(f.dir, filepath.FromSlash(path)))
	f.err = err
	return b
}

func (f *runFiles) decode(path string, v any) {
	if b := f.read(path); f.err == nil {
		if err := json.Unmarshal(b, v); err != nil {
			f.err = fmt.Errorf("%s: %w", path, err)
		}
	}
}

// at returns the time in path, or zero when the run has no such file.
func (f *runFiles) at(path string) time.Time {
	if _, err := os.Stat(filepath.Join(f.dir, path)); errors.Is(err, fs.ErrNotExist) {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(f.read(path))))
	if f.err == nil {
		f.err = err
	}
	return t
}

// unbound reports whether name is gone from the policy bindings that the
// API server listed after its deletion.
func (f *runFiles) unbound(name string) bool {
	left := string(f.read("bindings-left.txt"))
	return left != "" && !slices.ContainsFunc(strings.Fields(left), func(s string) bool { return strings.HasSuffix(s, "/"+name) })
}

// node returns the node of p, whose logs the caller reads next.
func (f *runFiles) node(p corev1.Pod) string {
	if f.err == nil && p.Spec.NodeName == "" {
		f.err = fmt.Errorf("the snapshot has no node of Pod %q", p.Name)
	}
	return p.Spec.NodeName
}

// record returns the event record in logs/NAME.log. Of a log with a line
// that cannot be read it has the events of the others: dra-voip-node-logs
// voids such a run.
func (f *runFiles) record(name string) []events.Event {
	record, _ := ReadEvents(bytes.NewReader(f.read("logs/" + name + ".log")))
	return record
}

// last returns the last event of record name.
func (f *runFiles) last(name string) events.Event {
	record := f.record(name)
	if len(record) == 0 {
		return events.Event{}
	}
	return record[len(record)-1]
}

// gate returns the gateIngress in the endpoint.json saved of relay.
func (f *runFiles) gate(relay string) files.EndpointListener {
	b := f.read("containers/" + relay + "-endpoint.json")
	if f.err != nil {
		return files.EndpointListener{}
	}
	e, err := files.DecodeEndpointJSON(b)
	f.err = err
	return e.GateIngress
}

// whole reports whether the watch of name ran until the test stopped it.
func (f *runFiles) whole(name string) bool {
	var end struct{ Whole bool }
	f.decode("watches/"+name+".watch.json", &end)
	return end.Whole
}

// watchedBy returns the versions that the watch of name saw.
func watchedBy[T any](f *runFiles, name string) []T {
	if f.err != nil {
		return nil
	}
	all, err := Watched[T](filepath.Join(f.dir, "watches", name+".json"))
	f.err = err
	return all
}

// snapshot holds the objects of a saved snapshot that judges read.
type snapshot struct {
	pods        []corev1.Pod
	claims      []resourceapi.ResourceClaim
	slices      []resourceapi.ResourceSlice
	epochs      []v1alpha1.RelayEpoch
	quarantines []v1alpha1.BlockQuarantine
	events      []corev1.Event
}

func (f *runFiles) snapshot(step string) snapshot {
	var list struct{ Items []json.RawMessage }
	path := "snapshots/" + step + ".json"
	f.decode(path, &list)
	var s snapshot
	for _, item := range list.Items {
		var o struct{ Kind string }
		err := json.Unmarshal(item, &o)
		switch o.Kind {
		case "Pod":
			err = add(&s.pods, item)
		case "ResourceClaim":
			err = add(&s.claims, item)
		case "ResourceSlice":
			err = add(&s.slices, item)
		case "RelayEpoch":
			err = add(&s.epochs, item)
		case "BlockQuarantine":
			err = add(&s.quarantines, item)
		case "Event":
			err = add(&s.events, item)
		}
		if err != nil {
			f.err = fmt.Errorf("%s: %w", path, err)
			return s
		}
	}
	return s
}

func add[T any](l *[]T, item []byte) error {
	var v T
	err := json.Unmarshal(item, &v)
	*l = append(*l, v)
	return err
}

// relay returns the Pod name in ns and the claim made for it, as far as
// the snapshot has them.
func (s snapshot) relay(ns, name string) Relay {
	var r Relay
	for _, p := range s.pods {
		if p.Namespace == ns && p.Name == name {
			r.Pod = p
		}
	}
	for _, st := range r.Pod.Status.ResourceClaimStatuses {
		for _, cl := range s.claims {
			if st.ResourceClaimName != nil && cl.Namespace == ns && cl.Name == *st.ResourceClaimName {
				r.Claim = cl
			}
		}
	}
	return r
}
