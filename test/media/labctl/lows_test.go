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

package labctl

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// lowsOver is withLows over a run of two and a half samples, with one of
// uses for each sample, the last for any further.
func lowsOver(t *testing.T, uses []hostUse, readErr error, end func() error) (l lab.Lows, runErr, err error) {
	synctest.Test(t, func(t *testing.T) {
		n := 0
		read := func() (hostUse, error) {
			u := uses[min(n, len(uses)-1)]
			if n++; n == len(uses) {
				return u, readErr
			}
			return u, nil
		}
		l, runErr, err = withLows(read, func() error {
			time.Sleep(2*sampleEvery + sampleEvery/2) //nolint:forbidigo // synctest's clock
			return end()
		})
	})
	return l, runErr, err
}

// The lows of a phase are those of a moment within it.
func TestLowsWithinPhase(t *testing.T) {
	use := func(mem, image, state int64, load float64) hostUse {
		return hostUse{mem, []lab.MountFree{{Roles: []string{"image", "evidence"}, AvailKiB: image}, {Roles: []string{"state"}, AvailKiB: state}}, load}
	}
	uses := []hostUse{use(900, 80, 70, 1), use(100, 80, 60, 71.25), use(500, 20, 70, 2), use(900, 80, 70, 1)}
	failed := errors.New("the phase failed")
	l, runErr, err := lowsOver(t, uses, nil, func() error { return failed })
	want := lab.Lows{Samples: 4, MemAvailableKiB: 100, FreeKiB: map[string]int64{"image": 20, "evidence": 20, "state": 60}, MaxLoad1: 71.25}
	if runErr != failed || err != nil || !reflect.DeepEqual(l, want) {
		t.Errorf("lows %+v, %v, %v; want %+v", l, runErr, err, want)
	}
	unread := errors.New("unread")
	if _, runErr, err := lowsOver(t, uses[:2], unread, func() error { return nil }); runErr != nil || err != unread {
		t.Errorf("a sample that failed: %v, %v", runErr, err)
	}
}

// synctest fails the test if the sampler outlives a phase that panics.
func TestLowsPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("the panic is gone")
			}
		}()
		_, _, _ = withLows(func() (hostUse, error) { return hostUse{}, nil }, func() error { panic("killed") })
	})
}

// The race detector sees a sampler that reads the Env the seeds phase
// writes its SSH key to.
func TestLowsDuringSeeds(t *testing.T) {
	needKeygen(t)
	synctest.Test(t, func(t *testing.T) {
		h := newFakeHost(t)
		newHostReads(t, h)
		e := upEnv(h)
		e.Exec = newTools(h).exec
		forUp(t, upPhase{"seeds", func(ctx context.Context, u *upRun) error {
			err := seeds(ctx, u)
			// A sample after the write, with nothing that orders the two.
			time.Sleep(sampleEvery + sampleEvery/2) //nolint:forbidigo // synctest's clock
			return err
		}})
		rec, err := Up(t.Context(), e, UpOptions{VMUser: "dravoip"})
		if err != nil {
			t.Fatal(err)
		}
		if l := rec.Phases[len(rec.Phases)-1].Lows; l == nil || l.Samples != 3 {
			t.Errorf("lows %+v, want 3 samples, one of them within the phase", l)
		}
	})
}

func TestReadHostUse(t *testing.T) {
	h := cleanHost(t)
	root, _ := newHostReads(t, h)
	u, err := readHostUse(h.env())
	if err != nil || u.memKiB != 41943040 || u.load1 != 1.5 || len(u.free) != 1 || u.free[0].AvailKiB != 200*gib {
		t.Errorf("%+v, %v", u, err)
	}
	for _, name := range []string{"proc/loadavg", "proc/meminfo"} {
		setFile(root, name, "x")
		if _, err := readHostUse(h.env()); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("a bad %s: %v", name, err)
		}
	}
}
