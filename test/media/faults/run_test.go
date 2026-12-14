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

package faults

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// fakeInjector records each load at the time since the start of a
// runner it made. nft does not take the drop of refuse.
type fakeInjector struct {
	at     time.Duration
	loads  []string
	refuse string
}

func (f *fakeInjector) runner() Runner {
	start := time.Unix(1000, 0)
	return Runner{Inj: f, Now: func() time.Time { return start.Add(f.at) },
		Sleep: func(ctx context.Context, d time.Duration) error {
			f.at += max(d, 0)
			return ctx.Err()
		}}
}

func (f *fakeInjector) InjectHold(id string, kind runjson.InjectionKind, match string) (runjson.Injection, string, error) {
	f.loads = append(f.loads, fmt.Sprintf("%v %s %s: %s", f.at, kind, id, match))
	if id == f.refuse {
		return runjson.Injection{ID: runjson.ID(id), Kind: kind}, "", nil
	}
	return runjson.Injection{ID: runjson.ID(id), Kind: kind, Observed: true}, "release " + id, nil
}

func (f *fakeInjector) Inject(id string, kind runjson.InjectionKind, rule string) (runjson.Injection, error) {
	f.loads = append(f.loads, fmt.Sprintf("%v %s %s: %s", f.at, kind, id, rule))
	return runjson.Injection{ID: runjson.ID(id), Kind: kind, Observed: true}, nil
}

func (f *fakeInjector) Counter(id string) (int64, error) {
	f.loads = append(f.loads, fmt.Sprintf("%v counter %s", f.at, id))
	return int64(len(id)), nil
}

func TestRun(t *testing.T) {
	f := &fakeInjector{refuse: "x"}
	steps := []Step{
		{ID: "bye-b", Kind: "sip-drop", Match: "bye", Off: 95 * time.Second},
		{ID: "media-b", Kind: "port-block", Match: "media", On: 20 * time.Second, Off: 95 * time.Second},
		{ID: "x", Kind: "port-block", Match: "x", On: 10 * time.Second, Off: 30 * time.Second},
		{ID: "late", Kind: "port-block", Match: "late", On: 100 * time.Second},
	}
	ins, err := f.runner().Run(t.Context(), time.Unix(1000, 0), steps)
	want := []string{
		"0s sip-drop bye-b: bye", "10s port-block x: x", "20s port-block media-b: media",
		"1m35s counter bye-b", "1m35s unblock bye-b-off: release bye-b",
		"1m35s counter media-b", "1m35s unblock media-b-off: release media-b",
		"1m40s port-block late: late",
	}
	if err != nil || !slices.Equal(f.loads, want) {
		t.Fatalf("Run: %v; loads\n%q\nwant\n%q", err, f.loads, want)
	}
	var got []string
	for _, in := range ins {
		got = append(got, fmt.Sprintf("%s %t %v", in.ID, in.Observed, in.NFTCounter))
	}
	if want := []string{"bye-b true &{0 5}", "x false <nil>", "media-b true &{0 7}", "bye-b-off true <nil>", "media-b-off true <nil>", "late true <nil>"}; !slices.Equal(got, want) {
		t.Errorf("records %q, want %q", got, want)
	}
}

func TestRunRefuses(t *testing.T) {
	for name, steps := range map[string][]Step{
		"off before on": {{ID: "a", On: 2 * time.Second, Off: time.Second}},
		"off at on":     {{ID: "a", On: time.Second, Off: time.Second}},
		"on before 0":   {{ID: "a", On: -time.Second}},
		"same ID":       {{ID: "a"}, {ID: "a", On: time.Second}},
		"release's ID":  {{ID: "a", Off: time.Second}, {ID: "a-off"}},
		"after release": {{ID: "a-off"}, {ID: "a", Off: time.Second}},
	} {
		f := &fakeInjector{}
		if _, err := f.runner().Run(t.Context(), time.Unix(1000, 0), steps); err == nil || !strings.Contains(err.Error(), "step a") || len(f.loads) > 0 {
			t.Errorf("%s: Run made %q, %v; want an error and no load", name, f.loads, err)
		}
	}
}

func TestRunCanceled(t *testing.T) {
	f := &fakeInjector{}
	ctx, cancel := context.WithCancel(t.Context())
	r := f.runner()
	sleep := r.Sleep
	r.Sleep = func(ctx context.Context, d time.Duration) error {
		if f.at > 0 {
			cancel()
		}
		return sleep(ctx, d)
	}
	ins, err := r.Run(ctx, time.Unix(1000, 0), []Step{{ID: "a", On: time.Second, Off: 2 * time.Second}})
	if !errors.Is(err, context.Canceled) || len(ins) != 1 || !ins[0].Observed {
		t.Errorf("Run = %+v, %v; want the drop and context.Canceled", ins, err)
	}
}
