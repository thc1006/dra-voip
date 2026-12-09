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
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

func TestLifecycle(t *testing.T) {
	exit := func(code int) error { return &containers.ExitError{Code: code} }
	for _, tc := range []struct {
		name           string
		stdout, stderr string
		err            error
		call           func(context.Context, *containers.Runtime) (any, error)
		argv           string
		want           any
		wantErr        bool
	}{
		{name: "exec", argv: `exec dravoip-x sh -c printf "q\n" > /run/pjsua/stdin`,
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) {
				return nil, rt.Exec(ctx, "dravoip-x", "sh", "-c", `printf "q\n" > /run/pjsua/stdin`)
			}},
		{name: "exec output", stdout: "0\n", argv: "exec dravoip-x kamcmd cfg.get tm cancel_b_method", want: "0\n",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) {
				b, err := rt.ExecOutput(ctx, "dravoip-x", "kamcmd", "cfg.get", "tm", "cancel_b_method")
				return string(b), err
			}},
		{name: "exec output exit", err: exit(1), argv: "exec dravoip-x kamcmd", wantErr: true,
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) {
				_, err := rt.ExecOutput(ctx, "dravoip-x", "kamcmd")
				if _, ok := errors.AsType[*containers.ExitError](err); !ok {
					return nil, fmt.Errorf("not an *ExitError: %w", err)
				}
				return nil, err
			}},
		{name: "wait", stdout: "137\n", argv: "wait dravoip-x", want: 137,
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) { return rt.Wait(ctx, "dravoip-x") }},
		{name: "logs", stdout: "out\n", stderr: "err\n", argv: "logs dravoip-x", want: "out\nerr\n",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) {
				b, err := rt.Logs(ctx, "dravoip-x")
				return string(b), err
			}},
		{name: "stop", argv: "stop -t 10 dravoip-x",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) {
				return nil, rt.Stop(ctx, "dravoip-x", 10*time.Second)
			}},
		{name: "pause", argv: "pause dravoip-x",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) {
				return nil, rt.Pause(ctx, "dravoip-x")
			}},
		{name: "unpause", argv: "unpause dravoip-x",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) {
				return nil, rt.Unpause(ctx, "dravoip-x")
			}},
		{name: "remove", argv: "rm -f dravoip-x",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) {
				return nil, rt.Remove(ctx, "dravoip-x")
			}},
		{name: "exists", argv: "container exists dravoip-x", want: true, call: exists},
		{name: "exists 1", err: exit(1), argv: "container exists dravoip-x", want: false, call: exists},
		{name: "exists 125", err: exit(125), argv: "container exists dravoip-x", wantErr: true, call: exists},
		{name: "exists in storage", argv: "container exists --external dravoip-x", want: true,
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) {
				return rt.ExistsInStorage(ctx, "dravoip-x")
			}},
		{name: "image exists", argv: "image exists img", want: true, call: imageExists},
		{name: "image exists 1", err: exit(1), argv: "image exists img", want: false, call: imageExists},
		{name: "image exists 125", err: exit(125), argv: "image exists img", wantErr: true, call: imageExists},
		{name: "image label", stdout: "v\n", argv: `image inspect --format {{index .Config.Labels "k"}} img`, want: "v",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) { return rt.ImageLabel(ctx, "img", "k") }},
		{name: "image label unset", stdout: "<no value>\n", argv: `image inspect --format {{index .Config.Labels "k"}} img`, want: "",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) { return rt.ImageLabel(ctx, "img", "k") }},
		{name: "image labels", stdout: `{"a":"1","b":""}` + "\n", argv: "image inspect --format {{json .Config.Labels}} img",
			want: map[string]string{"a": "1", "b": ""},
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) { return rt.ImageLabels(ctx, "img") }},
		{name: "image labels bad", stdout: "a=1\n", argv: "image inspect --format {{json .Config.Labels}} img", wantErr: true,
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) { return rt.ImageLabels(ctx, "img") }},
		{name: "version", stdout: "5.4.2\n", argv: "version --format {{.Client.Version}}", want: "5.4.2",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) { return rt.Version(ctx) }},
		{name: "image ID", stdout: "e0790a08\n", argv: "image inspect --format {{.Id}} img", want: "e0790a08",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) { return rt.ImageID(ctx, "img") }},
		{name: "image ID empty", stdout: "\n", argv: "image inspect --format {{.Id}} img", wantErr: true,
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) { return rt.ImageID(ctx, "img") }},
		{name: "container image", stdout: "e0790a08\n", argv: "container inspect --format {{.Image}} dravoip-x", want: "e0790a08",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) {
				return rt.ContainerImage(ctx, "dravoip-x")
			}},
		{name: "label", stdout: "r1\n", argv: `container inspect --format {{index .Config.Labels "k"}} dravoip-x`, want: "r1",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) { return rt.Label(ctx, "dravoip-x", "k") }},
		{name: "label unset", stdout: "<no value>\n", argv: `container inspect --format {{index .Config.Labels "k"}} dravoip-x`, want: "",
			call: func(ctx context.Context, rt *containers.Runtime) (any, error) { return rt.Label(ctx, "dravoip-x", "k") }},
		{name: "state", argv: "container inspect --format {{json .State}} dravoip-x",
			stdout: `{"Status":"exited","Running":false,"Pid":0,"ExitCode":137,"Error":"","StartedAt":"2026-12-09T08:00:00.5Z","FinishedAt":"2026-12-09T08:00:30.25Z"}`,
			want:   containers.State{ExitCode: 137, StartedAt: time.Date(2026, 12, 9, 8, 0, 0, 5e8, time.UTC), FinishedAt: time.Date(2026, 12, 9, 8, 0, 30, 25e7, time.UTC)},
			call:   func(ctx context.Context, rt *containers.Runtime) (any, error) { return rt.State(ctx, "dravoip-x") }},
		{name: "mac", stdout: "8a:1f:00:00:00:0b\n", argv: `container inspect --format {{(index .NetworkSettings.Networks "dravoip-n").MacAddress}} dravoip-x`,
			want: "8a:1f:00:00:00:0b", call: mac},
		{name: "mac empty", stdout: "\n", argv: `container inspect --format {{(index .NetworkSettings.Networks "dravoip-n").MacAddress}} dravoip-x`,
			wantErr: true, call: mac},
		{name: "died", stdout: "2026-12-09 08:00:30.2 +0000 UTC container died 3f2a (name=dravoip-x)\n", call: died,
			want: "2026-12-09 08:00:30.2 +0000 UTC container died 3f2a (name=dravoip-x)\n",
			argv: "events --filter container=dravoip-x --filter event=died --since 2026-12-09T08:00:00Z --until 2026-12-09T08:01:00.5Z"},
		{name: "not died", want: "", call: died,
			argv: "events --filter container=dravoip-x --filter event=died --since 2026-12-09T08:00:00Z --until 2026-12-09T08:01:00.5Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt, calls := fakeRuntime(tc.stdout, tc.stderr, tc.err)
			got, err := tc.call(t.Context(), rt)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
			if !tc.wantErr && tc.want != nil && fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
			if len(*calls) != 1 || strings.Join((*calls)[0], " ") != tc.argv {
				t.Errorf("argv %q, want %s", *calls, tc.argv)
			}
		})
	}
}

func exists(ctx context.Context, rt *containers.Runtime) (any, error) {
	return rt.Exists(ctx, "dravoip-x")
}

func mac(ctx context.Context, rt *containers.Runtime) (any, error) {
	return rt.MAC(ctx, "dravoip-x", "dravoip-n")
}

func died(ctx context.Context, rt *containers.Runtime) (any, error) {
	at := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	return rt.DiedEvents(ctx, "dravoip-x", at, at.Add(time.Minute+500*time.Millisecond))
}

func imageExists(ctx context.Context, rt *containers.Runtime) (any, error) {
	return rt.ImageExists(ctx, "img")
}

// TestExistsDocker covers docker, which has no exists commands.
func TestExistsDocker(t *testing.T) {
	notFound := &containers.ExitError{Code: 1, Stderr: "Error response from daemon: No such image: img:latest"}
	down := &containers.ExitError{Code: 1, Stderr: "Cannot connect to the Docker daemon"}
	ctr := "ps -a --filter name=^dravoip-x$ --format {{.Names}}"
	net := "network ls --filter name=^dravoip-x$ --format {{.Name}}"
	img := "image inspect --format {{.Id}} img"
	for _, tc := range []struct {
		name, stdout string
		err          error
		call         func(*containers.Runtime, context.Context, string) (bool, error)
		argv         string // empty for no call
		want, fails  bool
	}{
		{name: "container", stdout: "dravoip-x\n", call: (*containers.Runtime).Exists, argv: ctr, want: true},
		{name: "container missing", call: (*containers.Runtime).Exists, argv: ctr},
		{name: "container only like it", stdout: "dravoip-x-2\n", call: (*containers.Runtime).Exists, argv: ctr},
		{name: "container error", err: down, call: (*containers.Runtime).Exists, argv: ctr, fails: true},
		{name: "network", stdout: "dravoip-x\n", call: (*containers.Runtime).NetworkExists, argv: net, want: true},
		{name: "network missing", call: (*containers.Runtime).NetworkExists, argv: net},
		{name: "network error", err: down, call: (*containers.Runtime).NetworkExists, argv: net, fails: true},
		{name: "in storage", call: (*containers.Runtime).ExistsInStorage},
		{name: "image", stdout: "sha256:e0790a08\n", call: imageExistsDocker, argv: img, want: true},
		{name: "image missing", err: notFound, call: imageExistsDocker, argv: img},
		{name: "image error", err: down, call: imageExistsDocker, argv: img, fails: true},
		{name: "image error naming no such image", err: &containers.ExitError{Code: 125, Stderr: "No such image: img"},
			call: imageExistsDocker, argv: img, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt, calls := fakeRuntime(tc.stdout, "", tc.err)
			rt.Name = "docker"
			got, err := tc.call(rt, t.Context(), "dravoip-x")
			if (err != nil) != tc.fails || got != tc.want {
				t.Errorf("got %v, %v; want %v, error %v", got, err, tc.want, tc.fails)
			}
			var argv []string
			for _, c := range *calls {
				argv = append(argv, strings.Join(c, " "))
			}
			if want := []string{tc.argv}; tc.argv == "" && len(argv) > 0 || tc.argv != "" && !slices.Equal(argv, want) {
				t.Errorf("argv %q, want %q", argv, tc.argv)
			}
		})
	}
}

func imageExistsDocker(rt *containers.Runtime, ctx context.Context, _ string) (bool, error) {
	return rt.ImageExists(ctx, "img")
}

func TestLifecycleRefusesForeignName(t *testing.T) {
	rt, calls := fakeRuntime("", "", nil)
	for name, err := range map[string]error{
		"exec":    rt.Exec(t.Context(), "x-dravoip-a", "true"),
		"stop":    rt.Stop(t.Context(), "x-dravoip-a", time.Second),
		"pause":   rt.Pause(t.Context(), "x-dravoip-a"),
		"unpause": rt.Unpause(t.Context(), "x-dravoip-a"),
		"remove":  rt.Remove(t.Context(), "x-dravoip-a"),
	} {
		if err == nil {
			t.Errorf("%s accepted x-dravoip-a", name)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("Cmd called: %v", *calls)
	}
}

func TestDiedDocker(t *testing.T) {
	rt, calls := fakeRuntime("", "", nil)
	rt.Name = "docker"
	if _, err := died(t.Context(), rt); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || !slices.Contains((*calls)[0], "event=die") {
		t.Errorf("argv %q, want docker's event=die", *calls)
	}
}
