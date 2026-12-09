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

package g0a

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const dockerBridge = "br-0123456789ab"

// ask answers argv by f's rules without logging it.
func (f *fake) ask(argv ...string) error {
	joined := strings.Join(argv, " ")
	f.mu.Lock()
	var r reply
	for _, ru := range slices.Backward(f.rules) {
		if strings.HasPrefix(joined, ru.prefix) {
			r = ru.reply
			break
		}
	}
	f.mu.Unlock()
	if r == nil {
		f.t.Errorf("no rule for %s", joined)
		return nil
	}
	_, _, err := r(argv)
	return err
}

// dockerM01Host is m01Host as docker: containers and networks are listed,
// not checked with exists, and the bridge is read on the host, whose
// commands are logged as "host ...".
func dockerM01Host(t *testing.T) (*fake, *containers.Runtime) {
	f := m01Host(t)
	listed := func(kind string) reply {
		return func(args []string) (string, string, error) {
			name := strings.TrimSuffix(strings.TrimPrefix(args[slices.Index(args, "--filter")+1], "name=^"), "$")
			if f.ask(kind, "exists", name) != nil {
				return "", "", nil
			}
			return name + "\n", "", nil
		}
	}
	f.on("ps -a --filter name=^", listed("container")).
		on("network ls --filter name=^", listed("network")).
		on("network inspect --format {{.Id}} dravoip-g0a", fixed("0123456789abcdef"+strings.Repeat("0", 48)+"\n", nil)).
		on("host cat /proc/net/snmp", fixed(snmpIdle, nil)).
		on("host ip -s -j link show "+dockerBridge, fixed(linkStats("0"), nil)).
		on("host sudo -n tcpdump --version", fixed("tcpdump version 4.99.4\nlibpcap version 1.10.4\n", nil)).
		on("host ip -o link show "+dockerBridge, fixed(strings.ReplaceAll(linkPromisc, "podman4", dockerBridge), nil)).
		on("host lsmod", fixed(lsmodBrNF, nil)).
		on("host sh -c "+catOrAbsent+" sh /proc/sys/net/bridge/", fixed("0\n", nil)).
		on("host ip -d -j link show "+dockerBridge, fixed(bridgeLinkJ, nil)).
		on("host sudo -n /usr/sbin/nft -j list ruleset", fixed(natRuleset, nil))
	rt := f.runtime()
	rt.Name = "docker"
	rt.Host = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		return rt.Cmd(ctx, append([]string{"host"}, args...)...)
	}
	return f, rt
}

func TestRunM01Docker(t *testing.T) {
	f, rt := dockerM01Host(t)
	d := m01Deps(t, f)
	d.rt = rt
	dir := runDir(t)
	if err := runM01(t.Context(), d, dir, "r1", m01); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	callsInOrder(t, c,
		"ps -a --filter name=^dravoip-g0a-kamailio$", "network ls --filter name=^dravoip-g0a$", "image inspect --format {{.Id}}",
		"network create", run("relay-1"), "network inspect --format {{.Id}} dravoip-g0a", "host cat /proc/net/snmp",
		"host sudo -n tcpdump --version", "capture start "+dockerBridge, "host ip -s -j link show "+dockerBridge, run("ua-a "),
		// Only a container that docker lists is stopped.
		"capture stop", "stop -t 10 dravoip-g0a-ua-a", "rm -f dravoip-g0a-ua-a", "network rm dravoip-g0a")
	for _, call := range c {
		for _, podman := range []string{"container exists", "network exists", "image exists", "unshare ", "network inspect --format {{.NetworkInterface}}"} {
			if strings.HasPrefix(call, podman) {
				t.Errorf("podman's command on docker: %s", call)
			}
		}
		if strings.Contains(call, "--userns") {
			t.Errorf("keep-id on docker: %s", call)
		}
	}
	for _, ua := range []string{"ua-a", "ua-b"} {
		fi, err := os.Stat(filepath.Join(dir, ua, "out"))
		if err != nil {
			t.Error(err)
		} else if m := fi.Mode() & (fs.ModePerm | fs.ModeSticky); m != 0o777|fs.ModeSticky {
			t.Errorf("%s/out is %v, want 01777", ua, m)
		}
	}
}

func TestDockerHints(t *testing.T) {
	// The preflight's fixes for leftovers and a missing image.
	f := cleanHost(t).
		on("ps -a --filter label=io.dravoip.tool=g0run", fixed("dravoip-g0a-relay-1\n", nil)).
		on("ps -a --filter name=^", fixed("", nil)).
		on("network ls --filter name=^dravoip-g0a$", fixed("dravoip-g0a\n", nil)).
		on("image inspect --format {{.Id}} ", fixed("sha256:1\n", nil)).
		on("image inspect --format {{.Id}} "+kamailiocfg.Image, fixed("", &containers.ExitError{Code: 1, Stderr: "No such image: x"}))
	rt := f.runtime()
	rt.Name = "docker"
	wantErr(t, CheckClean(t.Context(), rt, topology.G0a(), m01, runContainers, false),
		"\n  docker rm -f dravoip-g0a-relay-1", "\n  docker network rm dravoip-g0a", "run docker pull "+kamailiocfg.Image)

	// The teardown's fixes for another run's container and network.
	f = downHost(t).
		on("ps -a --filter name=^", func(args []string) (string, string, error) {
			return strings.Trim(strings.TrimPrefix(args[3], "name="), "^$") + "\n", "", nil
		}).
		on("network ls --filter name=^dravoip-g0a$", fixed("dravoip-g0a\n", nil)).
		on(`container inspect --format {{index .Config.Labels "io.dravoip.run"}} dravoip-g0a-kamailio`, fixed("r0\n", nil)).
		on(`network inspect --format {{index .Labels "io.dravoip.run"}} dravoip-g0a`, fixed("r0\n", nil))
	s := downSession(t, f)
	s.rt.Name, s.capture = "docker", nil
	wantErr(t, down(t.Context(), s), "remove it with: docker rm -f dravoip-g0a-kamailio", "remove it with: docker network rm dravoip-g0a")

	f = newFake(t).on("wait dravoip-g0a-ua-a", fixed("x\n", nil))
	rt = f.runtime()
	rt.Name = "docker"
	if _, err := rt.Wait(t.Context(), "dravoip-g0a-ua-a"); err == nil || !strings.HasPrefix(err.Error(), "docker wait ") {
		t.Errorf("Wait = %v, want a docker wait error", err)
	}
}
