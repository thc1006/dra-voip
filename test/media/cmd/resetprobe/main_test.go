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
	"io"
	"strings"
	"testing"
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
