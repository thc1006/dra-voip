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
	"io"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/test/media/faults"
)

func TestDryRun(t *testing.T) {
	var out bytes.Buffer
	if rc := run([]string{"-dry-run", "-nft", "/usr/sbin/nft"}, &out, io.Discard); rc != 0 {
		t.Fatalf("exit %d", rc)
	}
	for _, want := range []string{`/usr/sbin/nft ["-f" "-"]`, `/usr/sbin/nft ["reset" "counters" "table" "inet" "dravoip_probe"]`,
		`/usr/sbin/nft ["reset" "rules" "table" "inet" "dravoip_probe"]`, `/usr/sbin/nft ["reset" "element" "inet" "dravoip_probe" "s" "{ 10.0.0.1 }"]`,
		`/usr/sbin/nft ["delete" "table" "inet" "dravoip_probe"]`, "table inet dravoip_probe {"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run lacks %s:\n%s", want, out.String())
		}
	}
}

func TestUsage(t *testing.T) {
	var stderr bytes.Buffer
	if rc := run([]string{"extra"}, io.Discard, &stderr); rc != 2 || !strings.HasPrefix(stderr.String(), "usage: resetprobe") {
		t.Errorf("exit %d, %q; want 2 and the usage", rc, stderr.String())
	}
}

// SIGINT, SIGTERM and SIGHUP cancel the probe, so that ProbeResets deletes
// its table, instead of ending the process.
func TestSignalCancels(t *testing.T) {
	old := probeResets
	t.Cleanup(func() { probeResets = old })
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		probeResets = func(ctx context.Context, _ string) (faults.ResetReport, error) {
			if err := syscall.Kill(os.Getpid(), sig); err != nil {
				return faults.ResetReport{}, err
			}
			<-ctx.Done()
			return faults.ResetReport{}, ctx.Err()
		}
		var stderr bytes.Buffer
		if rc := run(nil, io.Discard, &stderr); rc != 1 || !strings.Contains(stderr.String(), "context canceled") {
			t.Errorf("%v: exit %d, %q; want 1 and the canceled probe", sig, rc, stderr.String())
		}
	}
}
