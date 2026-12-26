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

package containertest_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/containers/containertest"
)

// recorder is a test that may have failed. It keeps what is printed and
// the cleanups.
type recorder struct {
	testing.TB
	failed   bool
	calls    []string
	cleanups []func()
}

func (r *recorder) Helper()          {}
func (r *recorder) Failed() bool     { return r.failed }
func (r *recorder) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }
func (r *recorder) Logf(format string, args ...any) {
	r.calls = append(r.calls, fmt.Sprintf(format, args...))
}

// runtime has a container whose log is "boom" and puts its calls in r's.
func (r *recorder) runtime() *containers.Runtime {
	return &containers.Runtime{Name: "podman", Cmd: func(_ context.Context, args ...string) ([]byte, []byte, error) {
		r.calls = append(r.calls, strings.Join(args, " "))
		if args[0] == "logs" {
			return nil, []byte("boom"), nil
		}
		return nil, nil, nil
	}}
}

func TestRemove(t *testing.T) {
	for failed, want := range map[bool][]string{
		false: {"rm -f dravoip-x"},
		true:  {"logs dravoip-x", "log of dravoip-x (error: <nil>):\nboom", "rm -f dravoip-x"},
	} {
		r := &recorder{TB: t, failed: failed}
		containertest.Remove(r, r.runtime(), "dravoip-x")
		if !slices.Equal(r.calls, want) {
			t.Errorf("failed %v: %q, want %q", failed, r.calls, want)
		}
	}
}

func TestRemoveEarly(t *testing.T) {
	for failed, want := range map[bool][]string{
		false: {"logs dravoip-x", "rm -f dravoip-x"},
		true:  {"logs dravoip-x", "rm -f dravoip-x", "log of dravoip-x, removed during the test (error: <nil>):\nboom"},
	} {
		r := &recorder{TB: t}
		containertest.RemoveEarly(r, r.runtime(), "dravoip-x")
		r.failed = failed
		for _, f := range r.cleanups {
			f()
		}
		if !slices.Equal(r.calls, want) {
			t.Errorf("failed %v: %q, want %q", failed, r.calls, want)
		}
	}
}
