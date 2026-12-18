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
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

const (
	linkPromisc = "5: podman4: <BROADCAST,MULTICAST,PROMISC,UP,LOWER_UP> mtu 1500 qdisc noqueue state UP mode DEFAULT\n"
	linkPlain   = "5: podman4: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1500 qdisc noqueue state UP mode DEFAULT\n"
)

// dockerHost is a docker runtime whose host commands reply and are logged,
// and whose docker commands answer the version.
func dockerHost(reply func(args []string) (string, error)) (*containers.Runtime, *[]string) {
	var log []string
	return &containers.Runtime{Name: "docker", Host: func(_ context.Context, args ...string) ([]byte, []byte, error) {
		log = append(log, strings.Join(args, " "))
		out, err := reply(args)
		return []byte(out), nil, err
	}, Cmd: func(context.Context, ...string) ([]byte, []byte, error) { return []byte("28.0.4\n"), nil, nil }}, &log
}

func TestPromiscSampler(t *testing.T) {
	var n atomic.Int32
	f := newFake(t).on("unshare --rootless-netns ip -o link show podman4", func([]string) (string, string, error) {
		switch n.Add(1) {
		case 1:
			return linkPromisc, "", nil
		case 2:
			return linkPlain, "", nil
		case 3:
			return "", "", exit(1)
		}
		return linkPromisc, "", nil
	})
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &session{rt: f.runtime(), dir: dir, now: time.Now}
	stop := s.samplePromisc(t.Context(), "podman4", promiscFile, 10*time.Millisecond)
	for n.Load() < 4 {
		time.Sleep(5 * time.Millisecond) //nolint:forbidigo // poll interval
	}
	if err := stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, promiscFile))
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if err != nil || len(lines) < 5 {
		t.Fatalf("%s = %q, %v; want 5 lines or more", promiscFile, b, err)
	}
	for i, want := range []string{" on", " off", " error: "} {
		if at, rest, _ := strings.Cut(lines[i], " "); !strings.HasPrefix(" "+rest, want) || !strings.HasSuffix(at, "Z") {
			t.Errorf("line %d is %q, want a UTC time and %q", i, lines[i], want)
		}
	}
	if !strings.HasSuffix(lines[len(lines)-1], " on") {
		t.Errorf("the reading at stop is %q", lines[len(lines)-1])
	}
	if got := len(f.calls()); got != len(lines) {
		t.Errorf("%d reads, %d lines", got, len(lines))
	}

	// docker's bridge is read on the host.
	rt, host := dockerHost(func([]string) (string, error) { return linkPromisc, nil })
	if on, err := readPromisc(t.Context(), rt, "br-1"); !on || err != nil || strings.Join(*host, "\n") != "ip -o link show br-1" {
		t.Errorf("readPromisc on docker = %v, %v; host calls %q", on, err, *host)
	}
	rt, _ = dockerHost(func([]string) (string, error) { return "garbage\n", nil })
	if _, err := readPromisc(t.Context(), rt, "br-1"); err == nil {
		t.Error("readPromisc took output with no flags")
	}
}

func TestTcpdumpVersions(t *testing.T) {
	const out = "tcpdump version 4.99.5\nlibpcap version 1.10.5 (with TPACKET_V3)\nOpenSSL 3.5.1 1 Jul 2025\n"
	rt, host := dockerHost(func([]string) (string, error) { return out, nil })
	tcpdump, libpcap, err := tcpdumpVersions(t.Context(), rt)
	if tcpdump != "4.99.5" || libpcap != "1.10.5" || err != nil || strings.Join(*host, "\n") != "sudo -n tcpdump --version" {
		t.Errorf("tcpdumpVersions = %q, %q, %v; host calls %q", tcpdump, libpcap, err, *host)
	}
	f := newFake(t).on("unshare --rootless-netns tcpdump --version", fixed("tcpdump version 4.99.5\n", nil))
	if _, _, err := tcpdumpVersions(t.Context(), f.runtime()); err == nil || !strings.Contains(err.Error(), "libpcap") {
		t.Errorf("tcpdumpVersions without libpcap = %v", err)
	}
	rt, _ = dockerHost(func([]string) (string, error) { return "", errors.New("not found") })
	if _, _, err := tcpdumpVersions(t.Context(), rt); err == nil {
		t.Error("tcpdumpVersions took a failed command")
	}
}
