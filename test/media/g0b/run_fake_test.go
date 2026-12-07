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
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const testRelease = "6.12.48+deb13-amd64"

// testBuild is the record of a healthy lab build.
func testBuild() lab.BuildRecord {
	r := lab.BuildRecord{Schema: 1, BuildID: "lab-20261207T100000Z-a1b2",
		HostStates: []lab.HostState{{Phase: "after:checks", Libvirt: "11.3.0", QEMU: "10.0.13",
			Kernel: lab.KernelState{Release: testRelease, BootID: "host-boot"}}},
		Forwarding: []lab.ForwardRead{{Phase: "before:prereq", Value: 1}}}
	return r
}

// labFake runs a G0b run's commands: on the lab host, where is "", or
// over ssh on the VM it names. answer may take a command; the healthy lab
// answers the rest.
type labFake struct {
	t      *testing.T
	mu     sync.Mutex
	calls  []string
	answer func(where string, argv []string) (out string, err error, ok bool)
}

func newLabFake(t *testing.T) *labFake { return &labFake{t: t} }

func (f *labFake) exec(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
	where := ""
	if argv[0] == "ssh" {
		_, addr, _ := strings.Cut(argv[len(argv)-3], "@")
		for _, v := range lab.G0b().VMs {
			if v.Mgmt.String() == addr {
				where = v.Name
			}
		}
		argv = unquote(f.t, argv[len(argv)-1])
	}
	f.mu.Lock()
	f.calls = append(f.calls, where+": "+strings.Join(argv, " "))
	f.mu.Unlock()
	if f.answer != nil {
		if out, err, ok := f.answer(where, argv); ok {
			return []byte(out), nil, err
		}
	}
	out, err := f.healthy(where, argv)
	return []byte(out), nil, err
}

func (f *labFake) healthy(where string, argv []string) (string, error) {
	cmd := strings.Join(argv, " ")
	return "", fmt.Errorf("the fake lab has no answer to %s on %q", cmd, where)
}

// testDeps runs on f with a healthy build and a clock that moves only
// when slept.
func testDeps(t *testing.T, f *labFake) Deps {
	var mu sync.Mutex
	mono := time.Duration(0)
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	return Deps{Exec: f.exec, SSH: testSSH(t), Lab: lab.G0b(), StateDir: t.TempDir(), Build: testBuild(),
		Now:  func() time.Time { mu.Lock(); defer mu.Unlock(); return t0.Add(mono) },
		Mono: func() time.Duration { mu.Lock(); defer mu.Unlock(); return mono },
		Sleep: func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			mono += d
			mu.Unlock()
			return ctx.Err()
		}}
}
