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

package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/state"
)

func TestUsage(t *testing.T) {
	t.Setenv("NODE_NAME", "worker-a")
	ok := []string{"--witness-source=none", "--managed-namespaces=voip-demo"}
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"no witness source", ok[1:], "--witness-source"},
		{"other witness source", append([]string{"--witness-source=etcd"}, ok[1:]...), "etcd"},
		{"no namespaces", ok[:1], "--managed-namespaces"},
		{"empty namespace", []string{"--witness-source=none", "--managed-namespaces=voip-demo,"}, `"voip-demo," has an empty namespace`},
		{"argument", append(ok, "extra"), "extra"},
		{"no node", append(ok, "--node-name="), "NODE_NAME"},
	} {
		var stderr bytes.Buffer
		if code := run(c.args, &bytes.Buffer{}, &stderr); code != 2 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%s: run = %d, %q; want 2 naming %s", c.name, code, stderr.String(), c.want)
		}
	}
}

// Only a commit whose outcome is unknown has an exit status of its own.
func TestExitStatus(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{fmt.Errorf("round: %w", &state.CommitError{TxID: 7, Unknown: true}), commitErrorExit},
		{&state.CommitError{TxID: 7}, 1},
		{errors.New("self check failed"), 1},
	} {
		if got := exitStatus(c.err); got != c.want {
			t.Errorf("exitStatus(%v) = %d, want %d", c.err, got, c.want)
		}
	}
}
