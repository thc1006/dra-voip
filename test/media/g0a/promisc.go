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
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

const (
	// promiscEvery is how often a capture reads its bridge's flags: the
	// bridge passes unicast between its ports to tcpdump only while
	// promiscuous.
	promiscEvery = time.Second
	// promiscFile has a line per reading: its UTC time, then on, off or
	// "error: " and why.
	promiscFile = "capture/promisc.txt"
)

// readPromisc reports whether bridge has the PROMISC flag. Not from
// /sys/class/net: rootless podman's network namespace has the host's /sys.
func readPromisc(ctx context.Context, rt *containers.Runtime, bridge string) (bool, error) {
	out, err := rt.InNetns(ctx, "ip", "-o", "link", "show", bridge)
	if err != nil {
		return false, err
	}
	_, rest, ok := strings.Cut(string(out), "<")
	flags, _, ok2 := strings.Cut(rest, ">")
	if !ok || !ok2 {
		return false, fmt.Errorf("no flags in %q", strings.TrimSpace(string(out)))
	}
	return slices.Contains(strings.Split(flags, ","), "PROMISC"), nil
}

// samplePromisc writes a reading of bridge's flags to file, as
// promiscFile, now, every interval and at stop. A failed reading becomes
// an error line and leaves the run alone; stop returns the first failure
// to write the file.
func (s *session) samplePromisc(ctx context.Context, bridge, file string, every time.Duration) (stop func(context.Context) error) {
	var werr error // written by one goroutine at a time
	sample := func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, captureWait)
		defer cancel()
		on, err := readPromisc(ctx, s.rt, bridge)
		line := map[bool]string{true: "on", false: "off"}[on]
		if err != nil {
			line = "error: " + strings.ReplaceAll(s.masked(err.Error()), "\n", "; ")
		}
		f, err := os.OpenFile(filepath.Join(s.dir, file), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
		if err == nil {
			_, err = fmt.Fprintf(f, "%s %s\n", utc(s.now()).Format(time.RFC3339Nano), line)
			err = errors.Join(err, f.Close())
		}
		if werr == nil {
			werr = err
		}
	}
	sample(ctx)
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				sample(ctx)
			}
		}
	}()
	return func(ctx context.Context) error {
		cancel()
		<-done
		sample(ctx)
		return werr
	}
}

var (
	tcpdumpVersion = regexp.MustCompile(`(?m)^tcpdump version (\S+)`)
	libpcapVersion = regexp.MustCompile(`(?m)^libpcap version (\S+)`)
)

// tcpdumpVersions returns the versions of the tcpdump and libpcap that
// capture the runtime's bridges.
func tcpdumpVersions(ctx context.Context, rt *containers.Runtime) (tcpdump, libpcap string, err error) {
	args := []string{"tcpdump", "--version"}
	if rt.Name == "docker" {
		// As DockerTcpdump runs it: sudo's secure_path may find another tcpdump.
		args = append([]string{"sudo", "-n"}, args...)
	}
	out, err := rt.InNetns(ctx, args...)
	if err != nil {
		return "", "", err
	}
	return ParseTcpdumpVersion(out)
}

// ParseTcpdumpVersion returns the tcpdump and libpcap versions that
// tcpdump --version printed in out.
func ParseTcpdumpVersion(out []byte) (tcpdump, libpcap string, err error) {
	t, l := tcpdumpVersion.FindSubmatch(out), libpcapVersion.FindSubmatch(out)
	if t == nil || l == nil {
		return "", "", fmt.Errorf("no tcpdump or libpcap version in %q", out)
	}
	return string(t[1]), string(l[1]), nil
}
