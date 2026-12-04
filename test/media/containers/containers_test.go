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

package containers_test

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// fakeRuntime records each argv and answers with the given output and error.
func fakeRuntime(stdout, stderr string, err error) (*containers.Runtime, *[][]string) {
	var calls [][]string
	return &containers.Runtime{Name: "podman", Cmd: func(_ context.Context, args ...string) ([]byte, []byte, error) {
		calls = append(calls, slices.Clone(args))
		return []byte(stdout), []byte(stderr), err
	}}, &calls
}

func TestNew(t *testing.T) {
	for _, tc := range []struct{ env, wantErr string }{
		{"", ""}, {"podman", ""}, {"docker", "not supported yet"}, {"nerdctl", "nerdctl"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv("CONTAINER_RUNTIME", tc.env)
			rt, err := containers.New()
			if tc.wantErr == "" && (err != nil || rt.Name != "podman" || rt.Cmd == nil) {
				t.Errorf("New() = %+v, %v", rt, err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("New() error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestStartArgs(t *testing.T) {
	base := " --memory=16g --memory-swap=16g"
	for _, tc := range []struct {
		name string
		spec containers.Spec
		want string
	}{{
		name: "ua",
		spec: containers.Spec{
			Name:    "dravoip-g0a-ua-a",
			Image:   "localhost/dra-voip/pjsua:2.18",
			Labels:  map[string]string{"io.dravoip.tool": "g0run", "io.dravoip.run": "r1"},
			Network: "dravoip-g0a",
			IP:      netip.MustParseAddr("10.77.10.21"),
			KeepID:  true,
			Tmpfs:   []string{"/run/pjsua:rw,size=256m,mode=1777"},
			Mounts:  []containers.Mount{{Host: "/x/ua-a/out", Container: "/out"}, {Host: "/x/ua-a/in", Container: "/in", ReadOnly: true}},
			Args:    []string{"pjsua-wrapper", "/out", "--null-audio"},
		},
		want: "run -d --pull=never --name dravoip-g0a-ua-a --label io.dravoip.run=r1 --label io.dravoip.tool=g0run" + base +
			" --network dravoip-g0a --ip 10.77.10.21 --userns=keep-id:uid=10001,gid=10001" +
			" --tmpfs /run/pjsua:rw,size=256m,mode=1777 -v /x/ua-a/out:/out -v /x/ua-a/in:/in:ro" +
			" localhost/dra-voip/pjsua:2.18 pjsua-wrapper /out --null-audio",
	}, {
		name: "no network",
		spec: containers.Spec{Name: "dravoip-x", Image: "img", IP: netip.MustParseAddr("10.77.10.5"), Args: []string{"a"}},
		want: "run -d --pull=never --name dravoip-x" + base + " --network none img a",
	}, {
		name: "workdir",
		spec: containers.Spec{Name: "dravoip-x", Image: "img", Workdir: "/cfg", Mounts: []containers.Mount{{Host: "/d", Container: "/cfg", ReadOnly: true}}},
		want: "run -d --pull=never --name dravoip-x" + base + " --network none -v /d:/cfg:ro -w /cfg img",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			rt, calls := fakeRuntime("", "", nil)
			if err := rt.Start(t.Context(), tc.spec); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(slices.Concat(*calls...), " "); got != tc.want {
				t.Errorf("argv\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestRunOnce(t *testing.T) {
	rt, calls := fakeRuntime("out ", "boom", &containers.ExitError{Code: 255, Stderr: "boom"})
	out, err := rt.RunOnce(t.Context(), containers.Spec{Name: "dravoip-x", Image: "img", Args: []string{"-c"}})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("RunOnce error = %v, want one containing boom", err)
	}
	if string(out) != "out boom" {
		t.Errorf("output %q, want stdout then stderr", out)
	}
	want := "run --rm --pull=never --name dravoip-x --memory=16g --memory-swap=16g --network none img -c"
	if got := strings.Join((*calls)[0], " "); got != want {
		t.Errorf("argv\n got %s\nwant %s", got, want)
	}
}

func TestDefaultCmd(t *testing.T) {
	t.Setenv("CONTAINER_RUNTIME", "")
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	rt.Name = "sh" // the default Cmd runs the program named at call time
	stdout, stderr, err := rt.Cmd(t.Context(), "-c", "echo o; echo e >&2; exit 3")
	exit, ok := errors.AsType[*containers.ExitError](err)
	if !ok || exit.Code != 3 || exit.Stderr != "e\n" || string(stdout) != "o\n" || string(stderr) != "e\n" {
		t.Errorf("Cmd = %q, %q, %v", stdout, stderr, err)
	}
}
