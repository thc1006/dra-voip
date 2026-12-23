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
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// labCalls are M14's call under test and its bystander X.
var labCalls = []g0a.Call{
	{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second},
	{Caller: "ua-d", Callee: "ua-c", Duration: 20 * time.Second},
}

// fakeSSH returns an SSH with a key file, and an Exec that records each
// remote command as its host and command and fails on host fail.
func fakeSSH(t *testing.T, ran *[]string, fail string) (lab.SSH, lab.Exec) {
	t.Helper()
	key := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(key, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
		host := argv[len(argv)-3]
		*ran = append(*ran, host+" "+argv[len(argv)-1])
		if host == fail {
			return nil, nil, errors.New("failed")
		}
		return nil, nil, nil
	}
	return lab.SSH{User: "dravoip", Key: key, KnownHosts: key}, e
}

func TestLabPush(t *testing.T) {
	var ran []string
	s, e := fakeSSH(t, &ran, "")
	dir := t.TempDir()
	bin := []byte("sipua binary")
	scripts := map[string][]byte{"ua-a": []byte(`[{"id": "a"}]`), "ua-d": []byte(`[{"id": "d"}]`)}
	push := pushUAs
	t.Cleanup(func() { pushUAs = push })
	pushUAs = func(_ context.Context, _ lab.Exec, _ lab.SSH, _ lab.Lab, _, runID string, calls ...g0a.Call) (map[string]lab.Manifest, error) {
		ran = append(ran, "push "+runID)
		if !slices.Equal(calls, labCalls) {
			t.Errorf("pushed the calls %v, want %v", calls, labCalls)
		}
		for _, ua := range []string{"ua-a", "ua-b", "ua-c", "ua-d"} {
			in := filepath.Join(dir, ua, "in")
			b, err := os.ReadFile(filepath.Join(in, "sipua"))
			fi, serr := os.Stat(filepath.Join(in, "sipua"))
			if err != nil || serr != nil || !bytes.Equal(b, bin) || fi.Mode().Perm()&0o111 == 0 {
				t.Errorf("%s's sipua at the push: %q, %v, %v, want %q and executable", ua, b, err, serr, bin)
			}
			b, err = os.ReadFile(filepath.Join(in, "script.json"))
			if want, ok := scripts[ua]; ok != (err == nil) || !bytes.Equal(b, want) {
				t.Errorf("%s's script.json at the push: %q, %v, want %q", ua, b, err, want)
			}
			if _, err := os.Stat(filepath.Join(in, "tone.wav")); err != nil {
				t.Errorf("%s has no play file at the push: %v", ua, err)
			}
		}
		return nil, nil
	}
	if err := labPush(t.Context(), e, s, lab.G0b(), topology.G0b(), dir, "r1", labCalls, bin, scripts); err != nil {
		t.Fatalf("labPush() = %v", err)
	}
	want := []string{"push r1", "dravoip@10.78.0.21 'mkdir' '--' '/var/lib/dravoip/runs/r1/triggers'",
		"dravoip@10.78.0.22 'mkdir' '--' '/var/lib/dravoip/runs/r1/triggers'"}
	if !slices.Equal(ran, want) {
		t.Errorf("labPush() ran %q, want %q", ran, want)
	}
}

func TestLabPushFails(t *testing.T) {
	for _, tc := range []struct {
		name, push, ssh string // the step that fails
		want            []string
		err             string
	}{
		{name: "push", push: "failed", want: []string{"push"}, err: "failed"},
		{name: "ua-2", ssh: "dravoip@10.78.0.22", want: []string{"push", "dravoip@10.78.0.21", "dravoip@10.78.0.22"}, err: "on ua-2: failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ran []string
			s, e := fakeSSH(t, &ran, tc.ssh)
			push := pushUAs
			t.Cleanup(func() { pushUAs = push })
			pushUAs = func(context.Context, lab.Exec, lab.SSH, lab.Lab, string, string, ...g0a.Call) (map[string]lab.Manifest, error) {
				ran = append(ran, "push")
				if tc.push != "" {
					return nil, errors.New(tc.push)
				}
				return nil, nil
			}
			err := labPush(t.Context(), e, s, lab.G0b(), topology.G0b(), t.TempDir(), "r1", labCalls, nil, nil)
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("labPush() = %v, want %q", err, tc.err)
			}
			for i, r := range ran {
				ran[i], _, _ = strings.Cut(r, " ")
			}
			if !slices.Equal(ran, tc.want) {
				t.Errorf("labPush() ran %q, want %q", ran, tc.want)
			}
		})
	}
}

func TestLabSpec(t *testing.T) {
	top := topology.G0b()
	ua, err := top.UA("ua-b")
	if err != nil {
		t.Fatal(err)
	}
	s := labSpec(top, ua, "r1", true)
	want := []string{"chrt", "-f", "20", "/in/sipua", "-ua", "ua-b", "-addr", "10.77.0.22:5060", "-proxy", "10.77.0.10:5060",
		"-rtp", "4000", "-tone", strconv.Itoa(ua.Tone), "-out", "/out", "-script", "/in/script.json"}
	if !slices.Equal(s.Args, want) {
		t.Errorf("Args = %q, want %q", s.Args, want)
	}
	mounts := []containers.Mount{
		{Host: "/var/lib/dravoip/runs/r1/ua-b/out", Container: "/out"},
		{Host: "/var/lib/dravoip/runs/r1/ua-b/in", Container: "/in", ReadOnly: true},
		{Host: "/var/lib/dravoip/runs/r1/triggers", Container: "/triggers", ReadOnly: true},
	}
	if !slices.Equal(s.Mounts, mounts) {
		t.Errorf("Mounts = %+v, want %+v", s.Mounts, mounts)
	}
	if s.Name != "dravoip-g0b-ua-b" || !s.HostNetwork || !slices.Equal(s.CapAdd, []string{"SYS_NICE"}) {
		t.Errorf("Name, HostNetwork, CapAdd = %q, %v, %q; want dravoip-g0b-ua-b, true, [SYS_NICE]", s.Name, s.HostNetwork, s.CapAdd)
	}
}
