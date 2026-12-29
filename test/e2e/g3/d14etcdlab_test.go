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

package g3

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// d14etcdlab.sh takes the two snapshots with nothing in between that writes
// the record, has relay-1's call up before it stops dra-voip-node and
// restores etcd, reads the record then, starts the watches and reverts
// worker-a. etcd-disk has relay-2 ask for a witness after that; the others
// let relay-1's Prepare go on.
func TestD14EtcdLab(t *testing.T) {
	t.Parallel()
	const (
		ssh      = "ssh dravoip@10.78.0.11 "
		stop     = ssh + "sudo systemctl stop kubelet\n"
		release  = "sudo touch /var/lib/dra-voip/d14-release"
		eo, etcd = "get endpointownerships -o json", "labctl etcd-snapshot -state"
	)
	call := []string{"pod/relay-1", "get setauthorities", "g0run lab m01 -reverted ", "/revert.json -state ", " -duration 420s\n", "media shown\n",
		"journal/c1/ng.journal\n", "logs -n voip-ns1 relay-1 -c relay\n", eo, "logs -n dra-voip-system", stop, "labctl etcd-restore -state", " -name d14 -lock-fd 3\n", eo, eo, "get blockquarantines",
		"get resourceslices --field-selector spec.nodeName=worker-a --watch", "get endpointownerships --field-selector metadata.name=r-a --watch", "labctl worker-revert"}
	end := []string{"get blockquarantines", "get blockquarantines", eo, "logs -n dra-voip-system", "labctl worker-snapshot-delete"}
	memory := [][]string{{"faults.json", "create -f", "fault-hits.log", "logs -n dra-voip-system", eo, "labctl worker-snapshot -state", "-memory\n", etcd, ssh + release},
		call, {ssh + "sudo ss -HKtnp dport = :443 && " + release, "fault-hits.log"}, end}
	for variant, want := range map[string][][]string{
		"etcd-disk":                   {{stop, eo, etcd, "labctl worker-snapshot -state", "-lock-fd 3\n", "nft -f -", "create -f"}, call, {"nft -f -", "create -f"}, end},
		"etcd-memory-after-witness":   memory,
		"etcd-memory-after-base-read": memory,
		"etcd-memory-after-cas":       memory,
	} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			out, calls, err := runD14Lab(t, "D14_VARIANT="+variant)
			if err != nil {
				t.Fatalf("d14etcdlab.sh: %v\ncalls:\n%s", err, calls)
			}
			for _, part := range want {
				if !labfake.InOrder(calls, part) {
					t.Errorf("d14etcdlab.sh's calls are not %q in order:\n%s", part, calls)
				}
			}
			// The fake's record and its witness never change.
			obs, err := D14(out)
			if err != nil || len(obs) != 5 || obs[0].Result != "holds" || obs[1].Result != "void" || obs[2].Result != "void" {
				t.Errorf("D14() of d14etcdlab.sh's run = %+v, %v; want 5 observations, d14-placement holding, the setup and the witness void", obs, err)
			}
			for _, f := range []string{"watch-whole", "dialogs-restored.txt", "record/journal-worker-a-c1.ng.journal", "state-granted.db"} {
				if _, err := os.Stat(filepath.Join(out, f)); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// A step on etcd that fails ends the run before the revert, and the fault
// and the worker's snapshot do not stay.
func TestD14EtcdLabFails(t *testing.T) {
	t.Parallel()
	_, calls, err := runD14Lab(t, "D14_VARIANT=etcd-memory-after-cas", "FAKE_ETCD_FAIL=1")
	if err == nil || strings.Contains(calls, "worker-revert") || !labfake.InOrder(calls, []string{"labctl etcd-snapshot", "sudo touch /var/lib/dra-voip/d14-release; sudo rm -f /var/lib/dra-voip/faults.json", "labctl worker-snapshot-delete"}) {
		t.Errorf("d14etcdlab.sh with a failing etcd-snapshot: %v, calls\n%s\nwant an error, no revert, and the clean-up", err, calls)
	}
}

// Without a quarantine, or with a watch that ended, the run still leaves
// its evidence.
func TestD14EtcdLabNothingFound(t *testing.T) {
	t.Parallel()
	out, calls, err := runD14Lab(t, "D14_VARIANT=etcd-disk", "FAKE_NOT_BACK=1", "D14_BACK=2", "D14_WITNESS=2", "FAKE_WATCH_ENDS=1")
	if err != nil {
		t.Fatalf("d14etcdlab.sh: %v\ncalls:\n%s", err, calls)
	}
	if n := strings.Count(calls, "create -f"); n != 1 {
		t.Errorf("%d relays were listed, want relay-1 alone as dra-voip-node did not come back", n)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); err == nil {
		t.Error("watch-whole is there though the watches ended")
	}
	if _, err := D14(out); err != nil {
		t.Errorf("D14() = %v", err)
	}
}

// A read of dra-voip-node's log that fails after whole lines leaves only a
// part of it, and the run goes on.
func TestD14EtcdLabLogFails(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"etcd-disk", "etcd-memory-after-cas"} {
		out, calls, err := runD14Lab(t, "D14_VARIANT="+variant, "FAKE_LAST_LOG=dravoip-event {}\n", "FAKE_LAST_LOG_EXIT=1")
		if err != nil {
			t.Fatalf("%s: %v\ncalls:\n%s", variant, err, calls)
		}
		if _, err := os.Stat(filepath.Join(out, "node-after.log")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: node-after.log: %v; want none", variant, err)
		}
		obs, err := D14(out)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range obs {
			if (o.Kind == "d14-no-new-grant" || o.Kind == "d14-fail-closed") && o.Result == "holds" {
				t.Errorf("%s: %+v without the log", variant, o)
			}
		}
	}
}
