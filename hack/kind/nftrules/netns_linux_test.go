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
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/nftcount"
)

const netnsChild = "DRAVOIP_NFTRULES_NETNS_CHILD"

// TestBatchesInNetns loads the media batch, the access batch and its
// removal twice into a network namespace of its own, as root of a new
// user namespace, and checks that the table and the media counter keep
// their handles. It runs only with CI=true: nftables objects are made
// only on disposable runners.
func TestBatchesInNetns(t *testing.T) {
	if os.Getenv(netnsChild) == "1" {
		batchesInNetns(t)
		return
	}
	if os.Getenv("CI") != "true" {
		t.Skip("creates nftables objects; runs only with CI=true")
	}
	cmd := exec.CommandContext(t.Context(), "unshare", "--user", "--map-root-user", "--net", "--",
		os.Args[0], "-test.run=^TestBatchesInNetns$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), netnsChild+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestBatchesInNetns") {
		t.Fatalf("in a new network namespace: %v\n%s", err, out)
	}
}

func batchesInNetns(t *testing.T) {
	e := entry(t, "10.89.0.3", 20000, 20255)
	in := manifests(t, "worker", "10.89.0.3", e)
	batch := func(write func(*strings.Builder) error) string {
		t.Helper()
		var b strings.Builder
		if err := write(&b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	nft := func(stdin string, args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "nft", args...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	access := batch(func(b *strings.Builder) error { return access(b, strings.NewReader(in), "worker", "10.89.0.205") })
	if out, err := nft(access, "-f", "-"); err == nil {
		t.Fatalf("the access batch made a table of its own:\n%s", out)
	}
	if out, err := nft(batch(func(b *strings.Builder) error { return rules(b, strings.NewReader(in), "worker") }), "-f", "-"); err != nil {
		t.Fatalf("media batch: %v\n%s", err, out)
	}
	table, err := nftcount.TableHandle(t.Context(), nftcount.Table)
	if err != nil {
		t.Fatal(err)
	}
	media, err := nftcount.Read(t.Context(), nftcount.Table, nftcount.MediaCounter(e.Name))
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-c", "-f", "-"}, {"-f", "-"}} {
		if out, err := nft(access, args...); err != nil {
			t.Fatalf("access batch with %v: %v\n%s", args, err, out)
		}
	}
	listed, _ := nft("", "list", "table", "inet", nftcount.Table)
	if !strings.Contains(listed, "chain input") || !strings.Contains(listed, `counter name "backend-syn"`) {
		t.Errorf("the access rules are not in the table:\n%s", listed)
	}
	counters := accessCounters([]owned{{name: e.Name}})
	for _, c := range counters {
		if _, err := nftcount.Read(t.Context(), nftcount.Table, c); err != nil {
			t.Errorf("counter %s with the access rules: %v", c, err)
		}
	}
	removal := batch(func(b *strings.Builder) error { return remove(b, strings.NewReader(in), "worker") })
	for i := range 2 {
		if out, err := nft(removal, "-f", "-"); err != nil {
			t.Fatalf("removal %d: %v\n%s", i+1, err, out)
		}
	}
	listed, _ = nft("", "list", "table", "inet", nftcount.Table)
	if strings.Contains(listed, "chain input") || strings.Contains(listed, "chain output") || strings.Contains(listed, "gate-") {
		t.Errorf("the access rules are still in the table:\n%s", listed)
	}
	for _, c := range counters {
		if _, err := nftcount.Read(t.Context(), nftcount.Table, c); !errors.Is(err, nftcount.ErrNotFound) {
			t.Errorf("counter %s after the removal: %v, want %v", c, err, nftcount.ErrNotFound)
		}
	}
	if h, err := nftcount.TableHandle(t.Context(), nftcount.Table); err != nil || h != table {
		t.Errorf("table handle %d, %v after the removal, want %d", h, err, table)
	}
	if c, err := nftcount.Read(t.Context(), nftcount.Table, nftcount.MediaCounter(e.Name)); err != nil || c.Handle != media.Handle {
		t.Errorf("media counter %+v, %v after the removal, want handle %d", c, err, media.Handle)
	}
}
