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
	"fmt"
	"io/fs"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// sampleEvery is the time between two samples of a phase; tests that do
// not look at the samples raise it.
var sampleEvery = time.Second

// hostUse is one sample of what a phase uses of the lab host.
type hostUse struct {
	memKiB int64
	free   []lab.MountFree
	load1  float64
}

func readHostUse(e Env) (hostUse, error) {
	var u hostUse
	var err error
	if u.memKiB, err = memAvailable(); err != nil {
		return u, err
	}
	if u.free, err = freeSpace(e); err != nil {
		return u, err
	}
	b, err := fs.ReadFile(hostRoot, "proc/loadavg")
	if err != nil {
		return u, err
	}
	if _, err := fmt.Sscan(string(b), &u.load1); err != nil {
		return u, fmt.Errorf("/proc/loadavg: %w", err)
	}
	return u, nil
}

// withLows runs run and samples the host with read before it, every
// sampleEvery and after it. The lows are valid unless readErr, the first
// failure of read, is set.
func withLows(read func() (hostUse, error), run func() error) (l lab.Lows, runErr, readErr error) {
	sample := func() {
		if readErr != nil {
			return
		}
		var u hostUse
		if u, readErr = read(); readErr == nil {
			addSample(&l, u)
		}
	}
	sample()
	done, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		tick := time.NewTicker(sampleEvery)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				sample()
			case <-done:
				return
			}
		}
	}()
	// Deferred, so that a run that panics leaves no sampler behind.
	defer func() {
		close(done)
		<-ended
		sample()
	}()
	runErr = run()
	return
}

func addSample(l *lab.Lows, u hostUse) {
	if l.Samples == 0 {
		l.MemAvailableKiB, l.FreeKiB = u.memKiB, map[string]int64{}
	}
	l.Samples++
	l.MemAvailableKiB = min(l.MemAvailableKiB, u.memKiB)
	l.MaxLoad1 = max(l.MaxLoad1, u.load1)
	for _, m := range u.free {
		for _, r := range m.Roles {
			if low, ok := l.FreeKiB[r]; !ok || m.AvailKiB < low {
				l.FreeKiB[r] = m.AvailKiB
			}
		}
	}
}
