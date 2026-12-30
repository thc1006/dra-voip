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
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/node"
	"github.com/thc1006/dra-voip/internal/state"
)

func TestUsage(t *testing.T) {
	t.Setenv("NODE_NAME", "worker-a")
	t.Setenv("POD_UID", "")
	ok := []string{"--witness-source=none", "--managed-namespaces=voip-demo"}
	// Past the flags, a start stops on this kubeconfig with exit 1.
	kc := "--kubeconfig=" + filepath.Join(t.TempDir(), "none")
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"no witness source", ok[1:], "--witness-source"},
		{"other witness source", append([]string{"--witness-source=etcd"}, ok[1:]...), "etcd"},
		{"no namespaces", ok[:1], "--managed-namespaces"},
		{"empty namespace", []string{"--witness-source=none", "--managed-namespaces=voip-demo,"}, `"voip-demo," has an empty namespace`},
		{"repeated namespace", []string{"--witness-source=none", "--managed-namespaces=voip-demo,voip-demo", kc}, "lists voip-demo twice"},
		{"invalid namespace", []string{"--witness-source=none", "--managed-namespaces=Voip_demo", kc}, `"Voip_demo" is not a namespace name`},
		{"argument", append(ok, "extra"), "extra"},
		{"no node", append(ok, "--node-name="), "NODE_NAME"},
		{"metrics on every address", append(ok, "--metrics-address=0.0.0.0:9400"), "not one address and port"},
		{"metrics on every IPv4-mapped address", append(ok, "--metrics-address=[::ffff:0.0.0.0]:9400"), "not one address and port"},
		{"metrics on a zoned address", append(ok, "--metrics-address=[::%lo]:9400"), "not one address and port"},
		{"metrics without a port", append(ok, "--metrics-address=10.78.0.11:0"), "not one address and port"},
		{"metrics without an address", append(ok, "--metrics-address=:9400"), "--metrics-address"},
		{"handover without a Pod", append(ok, "--handover-dir=/x", kc), "--pod-uid"},
		{"handover with metrics", append(ok, "--handover-dir=/x", "--pod-uid=7c0e", "--metrics-address=10.78.0.11:9400", kc), "cannot share"},
	} {
		var stderr bytes.Buffer
		if code := run(c.args, &bytes.Buffer{}, &stderr); code != 2 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%s: run = %d, %q; want 2 naming %s", c.name, code, stderr.String(), c.want)
		}
	}
}

// A commit whose outcome is unknown, each verdict a start refuses and a
// corrupt value a node ends at have an exit status of their own.
func TestExitStatus(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{fmt.Errorf("round: %w", &state.CommitError{TxID: 7, Unknown: true}), commitErrorExit},
		{&state.CommitError{TxID: 7}, 1},
		{errors.New("self check failed"), 1},
		{fmt.Errorf("start: %w", &state.RefusalError{Report: state.Report{Verdict: state.Unreadable}}), state.Unreadable.ExitCode()},
		{&state.RefusalError{Report: state.Report{Verdict: state.Incomplete}}, state.Incomplete.ExitCode()},
		{&state.RefusalError{Report: state.Report{Verdict: state.Foreign}}, state.Foreign.ExitCode()},
		{fmt.Errorf("run: %w", &node.CorruptError{Err: &state.ValueError{Verdict: state.Corrupt}}), state.Corrupt.ExitCode()},
		{&state.ValueError{Verdict: state.Corrupt}, 1},
	} {
		if got := exitStatus(c.err); got != c.want {
			t.Errorf("exitStatus(%v) = %d, want %d", c.err, got, c.want)
		}
	}
}
