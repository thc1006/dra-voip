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

package g0b

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

const ms = VMNS(time.Millisecond)

// tailRecord is a probe record on ua-1's clock with answered probes up to
// t2 lastMs, then a final line.
func tailRecord(lastMs float64) string {
	return probeLines(lastMs-2*99, 100, 0, 0) + "final 0 0 vmboot 200 7\n"
}

// The tail vector: the last wavpoll at 10000 ms, the recorder's
// disconnect at 10080 ms, both on ua-1's clock.
func TestStopTail(t *testing.T) {
	readings := []Reading{{"ua-1", "wavpoll", 10000 * ms}, {"ua-1", "recorder-disconnect", 10080 * ms}}
	for _, tc := range []struct {
		lastMs, margin float64
		covered        bool
	}{{10120, 40, false}, {10179, 99, false}, {10180, 100, true}} {
		d := testDeps(t, newLabFake(t))
		cov, err := probesOn(t, d, map[string]string{"ua-1": tailRecord(tc.lastMs)}).Stop(context.Background(), readings)
		if c := cov["ua-1"]; err != nil || c.Covered != tc.covered || c.MarginMs != tc.margin || c.LastReading != 10080*ms {
			t.Errorf("last probe at %v ms: %+v, %v", tc.lastMs, c, err)
		}
	}
}

func TestStopUsesAllReadings(t *testing.T) {
	for _, src := range []string{"w0", "wavpoll", "recorder-disconnect", "anchor"} {
		d := testDeps(t, newLabFake(t))
		readings := []Reading{{"ua-1", "wavpoll", 9000 * ms}, {"ua-1", src, 10080 * ms}}
		cov, err := probesOn(t, d, map[string]string{"ua-1": tailRecord(10179)}).Stop(context.Background(), readings)
		if err != nil || cov["ua-1"].Covered || cov["ua-1"].LastReading != 10080*ms {
			t.Errorf("latest is %s: %+v, %v", src, cov["ua-1"], err)
		}
	}
	d := testDeps(t, newLabFake(t))
	p := probesOn(t, d, map[string]string{"ua-1": tailRecord(10200), "ua-2": tailRecord(10200)})
	cov, err := p.Stop(context.Background(), []Reading{{"ua-1", "w0", 10000 * ms}})
	if err == nil || !strings.Contains(err.Error(), "no reading of ua-2") || cov["ua-2"].Covered {
		t.Errorf("ua-2 without readings: %+v, %v", cov, err)
	}
	for _, proc := range p.procs {
		if proc.(*fakeProc).interrupted != 1 {
			t.Error("a probe was not stopped")
		}
	}
	// A VM probed but outside the clock set may have no reading.
	p = probesOn(t, d, map[string]string{"ua-1": tailRecord(10200), "worker-b": tailRecord(10200)})
	p.clock = []string{"ua-1"}
	if cov, err := p.Stop(context.Background(), []Reading{{"ua-1", "w0", 10000 * ms}}); err != nil || len(cov) != 1 {
		t.Errorf("worker-b without readings: %+v, %v; want ua-1's coverage alone", cov, err)
	}
}

func TestStopAfterLastReading(t *testing.T) {
	d := testDeps(t, newLabFake(t))
	p := probesOn(t, d, map[string]string{"ua-1": probeLines(9900, 50, 0, 0)})
	proc := p.procs[0].(*fakeProc)
	sleep := d.Sleep
	grown := false
	p.d.Sleep = func(ctx context.Context, dt time.Duration) error {
		if proc.interrupted > 0 {
			t.Error("interrupted before the tail was covered")
		}
		if d.Mono() >= time.Second && !grown {
			grown = true
			if err := os.WriteFile(p.files[0], []byte(tailRecord(10200)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return sleep(ctx, dt)
	}
	cov, err := p.Stop(context.Background(), []Reading{{"ua-1", "wavpoll", 10080 * ms}})
	if err != nil || !cov["ua-1"].Covered || proc.interrupted != 1 || !proc.waited {
		t.Errorf("%+v, %v, %+v", cov, err, proc)
	}
	if d.Mono() >= 2*time.Second {
		t.Errorf("waited %v after the tail was covered", d.Mono())
	}
	// A record that never reaches the tail stops after 2 s.
	d = testDeps(t, newLabFake(t))
	p = probesOn(t, d, map[string]string{"ua-1": tailRecord(10100)})
	cov, err = p.Stop(context.Background(), []Reading{{"ua-1", "wavpoll", 10080 * ms}})
	if err != nil || cov["ua-1"].Covered || d.Mono() < 2*time.Second {
		t.Errorf("%+v, %v after %v", cov, err, d.Mono())
	}
	// No final line: the probe did not end as interrupted.
	p = probesOn(t, d, map[string]string{"ua-1": probeLines(9900, 200, 0, 0)})
	if _, err := p.Stop(context.Background(), []Reading{{"ua-1", "w0", 10000 * ms}}); err == nil || !strings.Contains(err.Error(), "no final line") {
		t.Errorf("a record without its final line: %v", err)
	}
}
