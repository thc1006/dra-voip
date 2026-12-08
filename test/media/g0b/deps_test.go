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
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/labctl"
)

func TestDepsCommands(t *testing.T) {
	f := newLabFake(t)
	f.answer = func(string, []string) (string, error, bool) { return "out", nil, true }
	d := testDeps(t, f)
	ctx := context.Background()
	if _, err := d.sudo(ctx, "nft", "flush", "ruleset"); err == nil {
		t.Error("sudo ran a command off the root allowlist")
	}
	for _, run := range []func() ([]byte, error){
		func() ([]byte, error) { return d.sudo(ctx, "nft", "list", "tables") },
		func() ([]byte, error) { return d.vm(ctx, "ua-2", "uname", "-r") },
		func() ([]byte, error) { return d.host(ctx, "lsmod") },
	} {
		if out, err := run(); err != nil || string(out) != "out" {
			t.Errorf("got %q, %v", out, err)
		}
	}
	want := []string{": sudo -n -- nft list tables", "ua-2: uname -r", ": lsmod"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls %q, want %q", f.calls, want)
	}
	if _, err := d.vm(ctx, "ua-9", "true"); err == nil {
		t.Error("ran on a VM the lab does not have")
	}
	f.answer = nil
	if _, err := d.host(ctx, "uptime"); err == nil || !strings.Contains(err.Error(), "uptime") {
		t.Errorf("a failed command: %v", err)
	}
}

func TestDepsEnv(t *testing.T) {
	d := testDeps(t, newLabFake(t))
	e := d.env()
	if e.URI != labctl.SystemURI || e.StateDir != d.StateDir || e.SSH != d.SSH || e.Lab.Names()[0] != "cp" {
		t.Errorf("env %+v", e)
	}
	if h, ok := d.buildHost(); !ok || h.Libvirt != "11.3.0" {
		t.Errorf("buildHost = %+v, %v", h, ok)
	}
	d.Build.HostStates = nil
	if _, ok := d.buildHost(); ok {
		t.Error("a build without host states has one")
	}
}
