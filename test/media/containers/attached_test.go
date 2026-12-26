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
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// nftHelper is a container in another one's network namespace.
var nftHelper = containers.Spec{Name: "dravoip-g0a-nft-helper", Image: "img", NetnsOf: "dravoip-g0a-relay-1",
	CapAdd: []string{"NET_ADMIN"}, Args: []string{"nftclock"}}

func TestRunAttached(t *testing.T) {
	var argv []string
	rt := &containers.Runtime{Name: "podman", Attach: func(ctx context.Context, args ...string) *exec.Cmd {
		argv = args
		return exec.CommandContext(ctx, "sh", "-c", `read l; echo "got $l"; echo oops >&2; exit 3`)
	}}
	var stderr bytes.Buffer
	in, out, wait, err := rt.RunAttached(t.Context(), nftHelper, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	want := "run -i --rm --pull=never --name dravoip-g0a-nft-helper --memory=16g --memory-swap=16g --log-driver k8s-file" +
		" --network container:dravoip-g0a-relay-1 --cap-add NET_ADMIN img nftclock"
	if got := strings.Join(argv, " "); got != want {
		t.Errorf("argv\n got %s\nwant %s", got, want)
	}
	if _, err := io.WriteString(in, "hello\n"); err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	b, err := io.ReadAll(out)
	if err != nil || string(b) != "got hello\n" {
		t.Errorf("stdout %q, %v; want the line written to stdin", b, err)
	}
	exit, ok := errors.AsType[*containers.ExitError](wait())
	if !ok || exit.Code != 3 || stderr.String() != "oops\n" {
		t.Errorf("wait: %v, stderr %q; want exit 3 and oops", exit, stderr.String())
	}
}

func TestRunAttachedDefault(t *testing.T) {
	// Without Attach it runs the program Name names: true takes any argv.
	rt := &containers.Runtime{Name: "true"}
	in, out, wait, err := rt.RunAttached(t.Context(), nftHelper, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	if b, err := io.ReadAll(out); err != nil || len(b) > 0 {
		t.Errorf("stdout %q, %v", b, err)
	}
	if err := wait(); err != nil {
		t.Errorf("wait: %v", err)
	}
}

func TestRunAttachedRefusesBadSpec(t *testing.T) {
	for name, change := range map[string]func(*containers.Spec){
		"foreign netns":     func(s *containers.Spec) { s.NetnsOf = "relay-1" },
		"netns and network": func(s *containers.Spec) { s.Network = "dravoip-g0a" },
		"empty capability":  func(s *containers.Spec) { s.CapAdd = []string{""} },
	} {
		called := false
		rt := &containers.Runtime{Name: "podman", Attach: func(ctx context.Context, args ...string) *exec.Cmd {
			called = true
			return exec.CommandContext(ctx, "true")
		}}
		s := nftHelper
		change(&s)
		if _, _, _, err := rt.RunAttached(t.Context(), s, nil); err == nil || called {
			t.Errorf("%s: accepted, or podman called", name)
		}
	}
}
