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
	"context"
	"io"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const (
	vethList  = "ua-1 sudo -n ip -o link show type veth"
	netnsList = "ua-1 sudo -n ip netns list"
	tableList = "ua-1 sudo -n nft list tables ip"
)

// uaNatLab is a current lab whose ua-1 makes and removes the NAT's veth,
// namespace and table. It returns the commands of lab.UANatUp and
// lab.UANatDown as ua-1 gets them.
func uaNatLab(t *testing.T) (h *vmHost, e Env, up, down []string) {
	tempHome(t)
	_, e = baseLab(t)
	if s, err := LoadState(e.StateDir); err != nil || s.Pending.Publish() != nil {
		t.Fatal(err)
	}
	h = newVMHost(t)
	ve := h.env()
	e.SSH = ve.SSH
	e.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		return ve.Exec(ctx, argv, stdin)
	}
	old := newEnv
	newEnv = func(flags, io.Writer) Env { return e }
	t.Cleanup(func() { newEnv = old })

	n, ua, err := nat.Behind(topology.G0b(), "ua-a", nat.Preserve)
	if err != nil {
		t.Fatal(err)
	}
	cmds, err := lab.UANatUp(n, ua.IP)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{vethList, netnsList, tableList} {
		h.run[l] = "other\n"
	}
	key := func(c []string) string {
		k := "ua-1 sudo -n " + strings.Join(c, " ")
		h.run[k] = ""
		return k
	}
	for _, c := range cmds {
		k := key(c)
		up = append(up, k)
		switch {
		case strings.Contains(k, "ip link add"):
			h.hook[k] = func() { h.run[vethList] = "5: uanat0@if2: <BROADCAST,MULTICAST> mtu 1500\n" }
		case strings.Contains(k, "netns add"):
			h.hook[k] = func() { h.run[netnsList] = lab.UANatNetns + " (id: 0)\n" }
		case c[0] == "nft":
			h.hook[k] = func() { h.run[tableList] = "table ip dravoip_nat\n" }
		}
	}
	for i, l := range []string{vethList, netnsList, tableList} {
		k := key(lab.UANatDown()[i])
		down = append(down, k)
		h.hook[k] = func() { h.run[l] = "" }
	}
	return h, e, up, down
}

// changes are the commands ua-1 got since the last call, without the lists.
func (h *vmHost) changes() []string {
	got := slices.DeleteFunc(h.ssh, func(k string) bool { return k == vethList || k == netnsList || k == tableList })
	h.ssh = nil
	return got
}

func TestMainUANat(t *testing.T) {
	h, e, up, down := uaNatLab(t)
	for _, tc := range []struct {
		cmd  string
		want []string
	}{
		{"ua-nat-down", nil},
		{"ua-nat-up", up},
		{"ua-nat-up", slices.Concat(down, up)},
		{"ua-nat-down", down},
		{"ua-nat-down", nil},
	} {
		if code, _, stderr := mainRun(tc.cmd, "-state", e.StateDir); code != 0 {
			t.Fatalf("%s: exit %d, %s", tc.cmd, code, stderr)
		}
		if got := h.changes(); !slices.Equal(got, tc.want) {
			t.Errorf("%s ran %q, want %q", tc.cmd, got, tc.want)
		}
	}
}

// The NAT commands run under the lab lock their parent holds on -lock-fd.
func TestMainUANatLockFD(t *testing.T) {
	h, e, up, down := uaNatLab(t)
	lock, err := Lock("proxy", e.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	for _, tc := range []struct {
		cmd  string
		want []string
	}{{"ua-nat-up", up}, {"ua-nat-down", down}} {
		if code, _, stderr := mainRun(tc.cmd, "-state", e.StateDir); code != 1 || !strings.Contains(stderr, "locked") {
			t.Errorf("%s without -lock-fd while locked: exit %d, %s", tc.cmd, code, stderr)
		}
		fd, err := syscall.Dup(int(lock.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := mainRun(tc.cmd, "-state", e.StateDir, "-lock-fd", strconv.Itoa(fd)); code != 0 {
			t.Errorf("%s with -lock-fd: exit %d, %s", tc.cmd, code, stderr)
		}
		if got := h.changes(); !slices.Equal(got, tc.want) {
			t.Errorf("%s ran %q, want %q", tc.cmd, got, tc.want)
		}
	}
}

// An interrupted UANatUp removes what it made and no more.
func TestUANatUpFails(t *testing.T) {
	h, e, up, down := uaNatLab(t)
	ctx, cancel := context.WithCancel(t.Context())
	i := slices.IndexFunc(up, func(k string) bool { return strings.Contains(k, " nft ") })
	h.hook[up[i]] = cancel
	h.vmFail[up[i]] = &lab.ExitError{Code: 1}
	n, ua, err := nat.Behind(topology.G0b(), "ua-a", nat.Preserve)
	if err != nil {
		t.Fatal(err)
	}
	if err := UANatUp(ctx, e, n, ua.IP); err == nil {
		t.Fatal("UANatUp succeeded without its table")
	}
	if got, want := h.changes(), slices.Concat(up[:i+1], down[:2]); !slices.Equal(got, want) {
		t.Errorf("UANatUp ran %q, want %q", got, want)
	}
}

func TestUANatDownStillThere(t *testing.T) {
	h, e, _, down := uaNatLab(t)
	h.run[netnsList] = lab.UANatNetns + "\n"
	delete(h.hook, down[1])
	if err := UANatDown(t.Context(), e); err == nil || !strings.Contains(err.Error(), lab.UANatNetns+" is still there") {
		t.Errorf("UANatDown = %v, want the namespace still there", err)
	}
}
