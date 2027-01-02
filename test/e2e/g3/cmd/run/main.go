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

// Command run runs an attempt of a G3 case with test/e2e/g3's Runner: the
// case's driver once for each variant, here or as named, each run judged
// into EVIDENCE/CASE/VARIANT, and the attempt's summary in EVIDENCE/CASE.
// It prints the verdict of each case in Also and then the attempt's, and
// exits 1 unless all are PASS. Each driver's kind cluster,
// DRAVOIP_DEMO_CLUSTER or else dravoip-g1-g3-CASE, is kept for a record
// of what the run ran on and then deleted.
//
// Usage: run -env=kind -evidence=EVIDENCE [-series=S -attempt=N -seed=SEED] CASE [VARIANT...]
//
//	run -env=lab -stage=STAGE -evidence=EVIDENCE [-lab-state=DIR -dry-run -keep-failed -preflight] [-series=S -attempt=N -seed=SEED -purpose=check|formal] CASE [VARIANT...]
//	run audit-series [-series=S] CASE EVIDENCE1 EVIDENCE2 EVIDENCE3
//	run audit-path OUT1 OUT2 OUT3
//	run audit-check -commit=SHA [-series=S -attempt=N] CASE|core EVIDENCE
//	run audit-pairs B01|B02 EVIDENCE...
//	run plan-pairs [-series=S -seed=SEED] B01|B02
//
// A formal attempt runs on the lab only, and all the case's variants.
// -dry-run with a seed prints the variants in the order the attempt would
// run them.
// With -keep-failed a check on the lab stops at the first variant that is
// not PASS and does not revert the lab, and no attempt starts until
// labctl revert has run. The verdicts for the cases in Also neither stop
// it nor keep the lab. With -preflight a check on the lab starts only if
// the preflight of a formal attempt passes.
//
// audit-path prints the verdict of a formal series of hack/lab/g2path.sh.
// audit-series reads the three attempts of a formal series on the lab and
// prints the verdict of the case and of each case in Also. It exits 1
// unless all of them are PASS. audit-check does so for one check of all
// variants, or with core for one of each core case. audit-pairs reads the
// attempts of B01 or B02 and prints their seeds, run IDs, hashes and
// verdicts as tables. plan-pairs runs nothing: it prints twelve attempts to
// run, whose seeds draw every order of the variants equally often.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// cases are the G3 cases, as docs/cases/g3.md runs them on kind, the trial
// case T01, the quiet window's checks Q01 to Q04 and the node maintenance
// O01 on the lab, the G2 cases of L5's drivers, which run on kind and on
// the lab, and on the lab NG02, M05, M12, the gate fault cases M10, M11,
// M16, NG05 and NG11, M07's restart of Kamailio, X04 and the SIP cases M06,
// M08, M09, M09-MVP, M13, M14, M19 and NG13 to NG15.
var cases = []g3.Case{
	{ID: "B01", LabDriver: "test/e2e/g3/b02lab.sh", G2: true, Relays: true, Blocks: 2, MediaPorts: 256, Variants: []g3.Variant{
		{Name: "dra", Env: []string{"B01_ARM=dra"}},
		{Name: "baseline", Env: []string{"B01_ARM=baseline"}, Install: []string{"baseline"}},
	}},
	{ID: "B02", LabDriver: "test/e2e/g3/b02lab.sh", G2: true, Blocks: 2, MediaPorts: 256, Variants: []g3.Variant{
		{Name: "dra", Install: []string{"relays"}},
		{Name: "kubevoip-widen", Driver: "test/e2e/g3/b02kvlab.sh", Env: []string{"B02_ARM=kubevoip-widen"}, Install: []string{"kubevoip"}},
		{Name: "kubevoip-replicas", Driver: "test/e2e/g3/b02kvlab.sh", Env: []string{"B02_ARM=kubevoip-replicas"}, Install: []string{"kubevoip"}},
	}},
	{ID: "B03", LabDriver: "test/e2e/g3/b03lab.sh", G2: true, Relays: true, Blocks: 2, MediaPorts: 256, Variants: []g3.Variant{
		{Name: "service", Env: []string{"B03_MODE=service"}, Install: []string{"kubevoip"}},
		{Name: "hostnetwork", Env: []string{"B03_MODE=hostnetwork"}, Install: []string{"kubevoip=hostnetwork"}},
	}},
	{ID: "D03", Driver: "test/e2e/g3/d03.sh", LabDriver: "test/e2e/g3/d03lab.sh", HoldsRelay: true, Faults: true, Variants: d03Groups,
		Lab: &g3.Case{HoldsRelay: true, Faults: true, Variants: slices.Concat(d03Groups, []g3.Variant{
			d03Points("prepare-config-write"), d03Points("prepare-cdi-write"), d03Points("prepare-readback"), d03Points("prepare-before-commit"),
			d03Points("files-after-claims-dir-fsync"), d03Points("unprepare-revoke-write"),
			d03Points("store-commit-error-before"), d03Points("store-commit-error-after"), d03Points("wid-after-chunk-reseal"),
			d03Points("reconcile-row5-files"), d03Points("confirm-before-write", "g2"),
			{Name: "create", Driver: "test/e2e/g3/d03keptlab.sh", Env: []string{"D03_GROUP=create"}},
			{Name: "corrupt", Driver: "test/e2e/g3/d03keptlab.sh", Env: []string{"D03_GROUP=corrupt"}},
			{Name: "journal", Driver: "test/e2e/g3/d03keptlab.sh", Env: []string{"D03_GROUP=journal"}, Install: []string{"g2", "relay-faults"}},
		})}},
	{ID: "D08", Driver: "hack/demo/handover.sh", LabDriver: "test/e2e/g3/d08lab.sh", Variants: []g3.Variant{
		{Name: "node-pod-deleted"},
		{Name: "node-sigkill", Env: []string{"D08_VARIANT=node-sigkill"}},
		{Name: "node-upgraded", Env: []string{"D08_VARIANT=node-upgraded"}},
		{Name: "node-rolled-back", Env: []string{"D08_VARIANT=node-rolled-back"}},
		{Name: "kubelet-restarted", Env: []string{"D08_VARIANT=kubelet-restarted"}},
		{Name: "containerd-restarted", Env: []string{"D08_VARIANT=containerd-restarted"}},
	}, Lab: &g3.Case{G2: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "node-pod-deleted"},
		{Name: "node-sigkill", Env: []string{"D08_VARIANT=node-sigkill"}},
		{Name: "node-upgraded", Env: []string{"D08_VARIANT=node-upgraded"}, Install: []string{"base-node"}},
		{Name: "node-rolled-back", Env: []string{"D08_VARIANT=node-rolled-back"}, Install: []string{"base-node"}},
		{Name: "kubelet-restarted", Env: []string{"D08_VARIANT=kubelet-restarted"}},
		{Name: "containerd-restarted", Env: []string{"D08_VARIANT=containerd-restarted"}},
	}}},
	{ID: "D09-P2", LabDriver: "test/e2e/g3/d09p2lab.sh", G2: true, Variants: []g3.Variant{{Name: "works", Install: []string{"handover"}}}},
	{ID: "D12", Driver: "test/e2e/g3/d12.sh", LabDriver: "test/e2e/g3/d12lab.sh", Variants: []g3.Variant{{Name: "revoked"}},
		Lab: &g3.Case{G2: true, Variants: []g3.Variant{{Name: "revoked"}}}},
	{ID: "D13", Driver: "test/e2e/g3/d13.sh", LabDriver: "test/e2e/g3/d13lab.sh", Variants: []g3.Variant{{Name: "new-machine"}},
		Lab: &g3.Case{Variants: []g3.Variant{
			{Name: "node-kept", Env: []string{"D13_VARIANT=node-kept"}},
			{Name: "node-deleted", Env: []string{"D13_VARIANT=node-deleted"}},
			{Name: "fast-rejoin", Env: []string{"D13_VARIANT=fast-rejoin"}},
			{Name: "old-back", Env: []string{"D13_VARIANT=old-back"}},
		}}},
	{ID: "D13-CALL", LabDriver: "test/e2e/g3/d13call.sh", G2: true, BlocksOn: "worker-a", Variants: []g3.Variant{{Name: "first-call"}}},
	{ID: "D14", Driver: "test/e2e/g3/d14.sh", LabDriver: "test/e2e/g3/d14lab.sh", Variants: []g3.Variant{{Name: "before-grant"}},
		Lab: &g3.Case{G2: true, HoldsRelay: true, Faults: true, Variants: []g3.Variant{
			{Name: "disk", Env: []string{"D14_VARIANT=disk"}},
			{Name: "memory-after-witness", Env: []string{"D14_VARIANT=memory-after-witness"}, Install: []string{"blocks=2"}},
			{Name: "memory-after-base-read", Env: []string{"D14_VARIANT=memory-after-base-read"}, Install: []string{"blocks=2"}},
			{Name: "memory-after-cas", Env: []string{"D14_VARIANT=memory-after-cas"}, Install: []string{"blocks=2"}},
			{Name: "memory-call", Env: []string{"D14_VARIANT=memory-call"}},
			{Name: "etcd-disk", Driver: "test/e2e/g3/d14etcdlab.sh", Env: []string{"D14_VARIANT=etcd-disk"}},
			{Name: "etcd-memory-after-witness", Driver: "test/e2e/g3/d14etcdlab.sh", Env: []string{"D14_VARIANT=etcd-memory-after-witness"}},
			{Name: "etcd-memory-after-base-read", Driver: "test/e2e/g3/d14etcdlab.sh", Env: []string{"D14_VARIANT=etcd-memory-after-base-read"}},
			{Name: "etcd-memory-after-cas", Driver: "test/e2e/g3/d14etcdlab.sh", Env: []string{"D14_VARIANT=etcd-memory-after-cas"}},
		}}},
	{ID: "F01", Driver: "test/e2e/g3/f01.sh", LabDriver: "test/e2e/g3/f01lab.sh", Variants: []g3.Variant{{Name: ""}},
		Lab: &g3.Case{G2: true, MediaPorts: 256, Variants: []g3.Variant{{Name: ""}}}},
	{ID: "F02", Driver: "test/e2e/g3/f02.sh", LabDriver: "test/e2e/g3/f02lab.sh", Variants: []g3.Variant{
		{Name: "cut", Env: []string{"F02_VARIANT=cut"}},
		{Name: "force-delete", Env: []string{"F02_VARIANT=force-delete"}},
		{Name: "node-deleted", Env: []string{"F02_VARIANT=node-deleted"}},
		{Name: "out-of-service", Env: []string{"F02_VARIANT=out-of-service"}},
	}},
	{ID: "F03", Driver: "test/e2e/g3/f02.sh", LabDriver: "test/e2e/g3/f02lab.sh", Variants: []g3.Variant{
		{Name: "pod", Env: []string{"F02_VARIANT=pod"}},
		{Name: "claim", Env: []string{"F02_VARIANT=claim"}},
	}},
	{ID: "F04", Driver: "test/e2e/g3/f04.sh", LabDriver: "test/e2e/g3/f04lab.sh", Variants: []g3.Variant{{Name: "cooling"}},
		Lab: &g3.Case{G2: true, Variants: []g3.Variant{
			{Name: "cooling"},
			{Name: "cooling-heuristic", Env: []string{"F04_MEDIA=heuristic"}, Install: []string{"no-strict-source"}},
			{Name: "cooling-delayed", Env: []string{"F04_MEDIA=delayed"}, Install: []string{"no-strict-source", "learning-delayed"}},
			// One call takes a block's four ports, so the next has the same.
			{Name: "late", Driver: "test/e2e/g3/f04late.sh", Install: []string{"media-ports=4"}},
			{Name: "late-heuristic", Driver: "test/e2e/g3/f04late.sh", Env: []string{"F04_MEDIA=heuristic"}, Install: []string{"media-ports=4", "no-strict-source"}},
			{Name: "late-delayed", Driver: "test/e2e/g3/f04late.sh", Env: []string{"F04_MEDIA=delayed"}, Install: []string{"media-ports=4", "no-strict-source", "learning-delayed"}},
		}}},
	{ID: "F06", Driver: "test/e2e/g2/f06.sh", LabDriver: "test/e2e/g2/f06.sh", G2: true, Relays: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "exec"},
		{Name: "second-start", Driver: "test/e2e/g2/k06.sh"},
	}},
	{ID: "K05", Driver: "test/e2e/g2/k05.sh", LabDriver: "test/e2e/g2/k05.sh", G2: true, Relays: true, Blocks: 2, Variants: []g3.Variant{{Name: "run"}}},
	{ID: "K06", Driver: "test/e2e/g2/k06.sh", LabDriver: "test/e2e/g2/k06.sh", G2: true, Relays: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "override", Driver: "test/e2e/g2/k05.sh", Env: []string{"K05_SET=k06"}},
		{Name: "second-start", Also: []string{"NG06"}},
	}},
	// Its stage is one of g2stage.sh -base.
	{ID: "UPGRADE", LabDriver: "test/e2e/g3/upgradelab.sh", G2: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "run", Install: []string{"base"}},
		{Name: "strict-source", Env: []string{"UPGRADE_STRICT=1"}, Install: []string{"base", "no-strict-source"}},
	}},
	{ID: "M03", Driver: "test/e2e/g2/m03.sh", LabDriver: "test/e2e/g2/m03.sh", G2: true, Blocks: 2, BlocksOn: "worker-a",
		Variants: []g3.Variant{{Name: "run"}}},
	{ID: "M06", LabDriver: "test/e2e/g2/sipcaselab.sh", G2: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "long", Env: []string{"SIPCASE_VARIANT=m06-long"}},
		{Name: "hold", Env: []string{"SIPCASE_VARIANT=m06-hold"}, Install: []string{"hash-table-tout=300"}},
	}},
	{ID: "M07", LabDriver: "test/e2e/g3/m07lab.sh", G2: true, Variants: []g3.Variant{
		{Name: "sigterm", Env: []string{"M07_VARIANT=sigterm"}, Install: withSIPp},
		{Name: "sigkill", Env: []string{"M07_VARIANT=sigkill"}, Install: withSIPp},
		{Name: "new-sigterm", Env: []string{"M07_VARIANT=sigterm", "M07_CALL=new"}, Install: withSIPp},
		{Name: "new-sigkill", Env: []string{"M07_VARIANT=sigkill", "M07_CALL=new"}, Install: withSIPp},
		{Name: "api-sigkill", Env: []string{"M07_VARIANT=sigkill", "M07_CALL=api"}, Install: withSIPp},
		{Name: "ringing-sigterm", Env: []string{"M07_VARIANT=sigterm", "M07_CALL=ringing"}, Install: withSIPp},
		{Name: "ringing-sigkill", Env: []string{"M07_VARIANT=sigkill", "M07_CALL=ringing"}, Install: withSIPp},
		{Name: "bye-sigterm", Env: []string{"M07_VARIANT=sigterm", "M07_CALL=bye"}, Install: withSIPp},
		{Name: "bye-sigkill", Env: []string{"M07_VARIANT=sigkill", "M07_CALL=bye"}, Install: withSIPp},
		{Name: "ack-sigterm", Env: []string{"M07_VARIANT=sigterm", "M07_CALL=ack"}, Install: withSIPp},
		{Name: "ack-sigkill", Env: []string{"M07_VARIANT=sigkill", "M07_CALL=ack"}, Install: withSIPp},
	}},
	{ID: "M08", LabDriver: "test/e2e/g2/sipcaselab.sh", G2: true, Blocks: 2,
		Variants: []g3.Variant{{Name: "run", Env: []string{"SIPCASE_VARIANT=m08"}}}},
	{ID: "M09", LabDriver: "test/e2e/g2/sipcaselab.sh", G2: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "change", Env: []string{"SIPCASE_VARIANT=m09-change"}, Install: []string{"codec-change"}},
		{Name: "refused", Env: []string{"SIPCASE_VARIANT=m09-refused"}, Install: []string{"codec-change"}},
		{Name: "restart", Env: []string{"SIPCASE_VARIANT=m09-restart"}, Install: []string{"codec-change"}},
	}},
	{ID: "M09-MVP", LabDriver: "test/e2e/g2/sipcaselab.sh", G2: true, Blocks: 2,
		Variants: []g3.Variant{{Name: "run", Env: []string{"SIPCASE_VARIANT=m09"}}}},
	// M05's and M10's drivers start the relays themselves.
	{ID: "M05", LabDriver: "test/e2e/g2/m05lab.sh", G2: true, RelayFaults: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "planned", Env: []string{"GATEFAULT_VARIANT=planned"}, Install: []string{"ten-uas"}},
		{Name: "sigterm", Env: []string{"GATEFAULT_VARIANT=sigterm"}, Install: []string{"ten-uas"}},
	}},
	{ID: "M10", LabDriver: "test/e2e/g2/gatefault-lab.sh", G2: true, RelayFaults: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "sigterm", Env: []string{"GATEFAULT_CASE=M10", "GATEFAULT_VARIANT=sigterm"}, Also: []string{"NG09"}, OracleCall: "call-a"},
		{Name: "planned", Env: []string{"GATEFAULT_CASE=M10", "GATEFAULT_VARIANT=planned"}, Also: []string{"NG09"}, OracleCall: "call-a"},
	}},
	{ID: "M11", LabDriver: "test/e2e/g2/gatefault-lab.sh", G2: true, Relays: true, RelayFaults: true, Blocks: 2,
		Variants: []g3.Variant{{Name: "run", Env: []string{"GATEFAULT_CASE=M11"}, OracleCall: "x-1"}}},
	{ID: "M12", LabDriver: "test/e2e/g2/x04lab.sh", G2: true, Blocks: 2, BlocksOn: "worker-a", MediaPorts: 4,
		Variants: []g3.Variant{{Name: "replay", Env: []string{"X04_VARIANT=replay"}}}},
	{ID: "M13", LabDriver: "test/e2e/g2/sipcaselab.sh", G2: true, Blocks: 2,
		Variants: []g3.Variant{{Name: "refuse", Env: []string{"SIPCASE_VARIANT=m13-refuse"}}}},
	// The gate's test build holds the offer of the first two. NG12 is
	// judged by the variants that cancel no re-INVITE.
	{ID: "M14", LabDriver: "test/e2e/g2/sipcaselab.sh", G2: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "retransmit", Env: []string{"SIPCASE_VARIANT=m14-retransmit"}, Install: []string{"relay-faults"}, Also: []string{"NG12"}},
		{Name: "cancel-in-offer", Env: []string{"SIPCASE_VARIANT=m14-cancel-in-offer"}, Install: []string{"relay-faults"}, Also: []string{"NG12"}},
		{Name: "crossing-cancel-first", Env: []string{"SIPCASE_VARIANT=m14-crossing-cancel-first"}, Also: []string{"NG12"}},
		{Name: "crossing-200-first", Env: []string{"SIPCASE_VARIANT=m14-crossing-200-first"}, Also: []string{"NG12"}},
		{Name: "reinvite-cancel", Env: []string{"SIPCASE_VARIANT=m14-reinvite-cancel"}},
	}},
	{ID: "M16", LabDriver: "test/e2e/g2/gatefault-lab.sh", G2: true, Relays: true, RelayFaults: true, Blocks: 2,
		Variants: []g3.Variant{{Name: "run", Env: []string{"GATEFAULT_CASE=M16"}, Also: []string{"NG10"}, OracleCall: "x-1"}}},
	{ID: "M17", Driver: "test/e2e/g2/m17.sh", LabDriver: "test/e2e/g2/m17.sh", G2: true, Relays: true, HoldsRelay: true, Blocks: 2,
		Variants: []g3.Variant{
			{Name: "listen", Env: []string{"M17_HOLD=listen"}, Also: []string{"NG04"}},
			{Name: "bound", Env: []string{"M17_HOLD=bound"}, Also: []string{"NG04"}},
		}, Lab: &g3.Case{G2: true, Relays: true, HoldsRelay: true, Blocks: 2, Variants: []g3.Variant{
			{Name: "listen", Env: []string{"M17_HOLD=listen"}, Also: []string{"NG04"}},
			{Name: "bound", Env: []string{"M17_HOLD=bound"}, Also: []string{"NG04"}},
			{Name: "replaced", Driver: "test/e2e/g2/gatefault-lab.sh", Env: []string{"GATEFAULT_CASE=M17"}, Install: []string{"relay-faults"}, OracleCall: "x-1"},
			{Name: "before-child", Driver: "test/e2e/g2/gatefault-lab.sh", Env: []string{"GATEFAULT_CASE=M17", "GATEFAULT_VARIANT=before-child"},
				Install: []string{"relay-faults", "blocks=3"}},
		}}},
	{ID: "M18", Driver: "test/e2e/g2/m18.sh", LabDriver: "test/e2e/g2/m18.sh", G2: true, Relays: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "worker", Env: []string{"M18_PART=worker"}},
		{Name: "keys", Env: []string{"M18_PART=keys"}},
	}, Lab: &g3.Case{G2: true, Relays: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "worker", Env: []string{"M18_PART=worker"}},
		{Name: "keys", Env: []string{"M18_PART=keys"}},
		// Kind has no lab bridge to forge packets at.
		{Name: "bridge", Env: []string{"M18_PART=bridge"}},
	}}},
	{ID: "M19", LabDriver: "test/e2e/g2/sipcaselab.sh", G2: true, Blocks: 2,
		Variants: []g3.Variant{
			{Name: "refuse", Env: []string{"SIPCASE_VARIANT=m19-refuse"}, Install: []string{"rollback"}},
			{Name: "mixed", Env: []string{"SIPCASE_VARIANT=m19-mixed"}, Install: []string{"rollback"}},
		}},
	{ID: "N02-REPAIR", LabDriver: "test/e2e/g3/n02repair.sh", G2: true, MediaPorts: 4, Variants: []g3.Variant{{Name: "move"}}},
	{ID: "NG02", LabDriver: "test/e2e/g2/m18.sh", G2: true, Relays: true, Blocks: 2,
		Variants: []g3.Variant{{Name: "run", Env: []string{"M18_PART=ng02"}}}},
	{ID: "NG03", Driver: "test/e2e/g2/m18.sh", LabDriver: "test/e2e/g2/m18.sh", G2: true, Relays: true, Blocks: 2,
		Variants: []g3.Variant{{Name: "run", Env: []string{"M18_PART=ng03"}}}},
	{ID: "NG05", LabDriver: "test/e2e/g2/gatefault-lab.sh", G2: true, Relays: true, RelayFaults: true, Blocks: 2,
		Variants: []g3.Variant{{Name: "run", Env: []string{"GATEFAULT_CASE=NG05"}, OracleCall: "x-1"}}},
	{ID: "NG07", Driver: "test/e2e/g2/ng07.sh", LabDriver: "test/e2e/g2/ng07.sh", G2: true, Relays: true, Blocks: 2, Variants: []g3.Variant{{Name: "run"}}},
	{ID: "NG08", Driver: "test/e2e/g2/k05.sh", LabDriver: "test/e2e/g2/k05.sh", G2: true, Relays: true, Blocks: 2,
		Variants: []g3.Variant{{Name: "run", Env: []string{"K05_SET=ng08"}}}},
	{ID: "NG11", LabDriver: "test/e2e/g2/gatefault-lab.sh", G2: true, Relays: true, RelayFaults: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "delete-delay", Env: []string{"GATEFAULT_CASE=NG11", "GATEFAULT_VARIANT=delete-delay"}, OracleCall: "x-1"},
		{Name: "early", Env: []string{"GATEFAULT_CASE=NG11", "GATEFAULT_VARIANT=early"}},
		{Name: "tombstone", Env: []string{"GATEFAULT_CASE=NG11", "GATEFAULT_VARIANT=tombstone"}, OracleCall: "x-1"},
	}},
	{ID: "NG13", LabDriver: "test/e2e/g2/sipcaselab.sh", G2: true, Blocks: 2,
		Variants: []g3.Variant{{Name: "refused", Env: []string{"SIPCASE_VARIANT=ng13-refused"}}}},
	{ID: "NG14", LabDriver: "test/e2e/g2/sipcaselab.sh", G2: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "refuse", Env: []string{"SIPCASE_VARIANT=m13-refuse"}},
		{Name: "cancel", Env: []string{"SIPCASE_VARIANT=ng14-cancel"}},
	}},
	{ID: "NG15", LabDriver: "test/e2e/g2/sipcaselab.sh", G2: true, Blocks: 2,
		Variants: []g3.Variant{
			{Name: "untracked", Env: []string{"SIPCASE_VARIANT=ng15-untracked"}, Install: []string{"rollback", "untracked"}},
			{Name: "node", Env: []string{"SIPCASE_VARIANT=ng15-node"}, Install: []string{"rollback"}},
			{Name: "controller", Env: []string{"SIPCASE_VARIANT=ng15-controller"}, Install: []string{"rollback"}},
			{Name: "pod", Env: []string{"SIPCASE_VARIANT=ng15-pod"}, Install: []string{"rollback"}},
			{Name: "kamailio", Env: []string{"SIPCASE_VARIANT=ng15-kamailio"}, Install: []string{"rollback"}},
			{Name: "kamailio-lost", Env: []string{"SIPCASE_VARIANT=ng15-kamailio-lost"}, Install: []string{"rollback"}},
			{Name: "resend", Env: []string{"SIPCASE_VARIANT=ng15-resend"}, Install: []string{"rollback"}},
			{Name: "late", Env: []string{"SIPCASE_VARIANT=ng15-late"}, Install: []string{"rollback", "relay-faults"}},
			{Name: "race", Env: []string{"SIPCASE_VARIANT=ng15-race"}, Install: []string{"rollback", "relay-faults"}},
			{Name: "past-drain", Env: []string{"SIPCASE_VARIANT=ng15-past-drain"}, Install: []string{"rollback", "relay-faults"}},
			{Name: "rtpengine", Env: []string{"SIPCASE_VARIANT=ng15-rtpengine"}, Install: []string{"rollback"}},
			{Name: "gate", Env: []string{"SIPCASE_VARIANT=ng15-gate"}, Install: []string{"rollback"}},
		}},
	{ID: "O01", LabDriver: "test/e2e/g3/o01lab.sh", G2: true, Blocks: 2, Variants: []g3.Variant{
		{Name: "maintenance", Env: []string{"O01_VARIANT=maintenance"}},
		{Name: "reboot", Env: []string{"O01_VARIANT=reboot"}},
		{Name: "retire", Env: []string{"O01_VARIANT=retire"}, Install: []string{"blocks=1"}},
		{Name: "kamailio", Env: []string{"O01_VARIANT=kamailio"}, Install: []string{"kamailio-on=worker-a"}},
		{Name: "unregistered", Env: []string{"O01_VARIANT=unregistered"}, Install: []string{"blocks=1"}},
	}},
	{ID: "PROXY", LabDriver: "test/e2e/g3/proxylab.sh", G2: true, BlocksOn: "worker-a", Variants: []g3.Variant{
		{Name: "declared", Install: []string{"declare-proxy"}},
		{Name: "undeclared"},
	}},
	{ID: "Q01", LabDriver: "test/e2e/g3/q01lab.sh", G2: true, Variants: []g3.Variant{
		{Name: "audit", Env: []string{"Q01_VARIANT=audit"}},
		{Name: "reset", Env: []string{"Q01_VARIANT=reset"}},
	}},
	{ID: "Q02", LabDriver: "test/e2e/g3/q02lab.sh", Variants: []g3.Variant{{Name: "callee"}}, G2: true},
	{ID: "Q03", LabDriver: "test/e2e/g3/q03lab.sh", Variants: []g3.Variant{{Name: "vad"}}, G2: true},
	{ID: "Q04", LabDriver: "test/e2e/g3/q04lab.sh", G2: true, BlocksOn: "worker-a", MediaPorts: 8, Variants: []g3.Variant{
		{Name: "strict-source"},
		{Name: "any-source", Install: []string{"no-strict-source"}},
	}},
	{ID: "T01", LabDriver: "test/e2e/g3/t01.sh", Variants: []g3.Variant{{Name: "relay-ready"}}, G2: true, Blocks: 2},
	{ID: "X02", LabDriver: "test/e2e/g3/x02lab.sh", G2: true, BlocksOn: "worker-a", MediaPorts: 256,
		Variants: []g3.Variant{{Name: "ladder", Install: []string{"load-uas"}}}},
	{ID: "X03", Driver: "test/e2e/g3/x03.sh", LabDriver: "test/e2e/g3/x03lab.sh", G2: true, Variants: []g3.Variant{
		{Name: "sigterm", Env: []string{"X03_VARIANT=sigterm"}},
		{Name: "sigkill", Env: []string{"X03_VARIANT=sigkill"}},
	}},
	{ID: "X04", LabDriver: "test/e2e/g2/x04lab.sh", G2: true, Blocks: 2, BlocksOn: "worker-a", MediaPorts: 4, Variants: []g3.Variant{
		{Name: "main", Env: []string{"X04_VARIANT=main"}},
		{Name: "restart-before-drain", Env: []string{"X04_VARIANT=restart-before-drain"}},
		{Name: "refuse", Env: []string{"X04_VARIANT=refuse"}},
		{Name: "stale-sender", Env: []string{"X04_VARIANT=stale-sender"}},
	}},
}

// withSIPp installs the lab for a driver that has SIPp place calls.
var withSIPp = []string{"media-ports=256", "load-uas"}

// d03Groups are D03's groups of fault points, as on kind.
var d03Groups = []g3.Variant{d03Points("prepare"), d03Points("files"), d03Points("authorize"), d03Points("unprepare")}

// d03Points is D03's variant name with its fault points, on a lab with the
// install options.
func d03Points(name string, install ...string) g3.Variant {
	return g3.Variant{Name: name, Env: []string{"D03_POINTS=" + strings.Join(g3.D03Points[name], " ")}, Install: install}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "audit-path" {
		return auditPath(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "audit-series" {
		return auditSeries(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "audit-check" {
		return auditCheck(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "audit-pairs" {
		return auditPairs(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "plan-pairs" {
		return planPairs(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	env := fs.String("env", "", "where the case runs: kind or lab")
	stage := fs.String("stage", "", "on the lab, the stage hack/lab/g3.sh installs from")
	labState := fs.String("lab-state", "", "on the lab, labctl's state directory; LAB_STATE or ~/dra-voip-lab by default")
	dry := fs.Bool("dry-run", false, "on the lab, print each step instead of running it")
	keepFailed := fs.Bool("keep-failed", false, "on the lab, stop a check at the first variant that is not PASS and do not revert the lab")
	preflight := fs.Bool("preflight", false, "on the lab, start a check only if the preflight of a formal attempt passes")
	evidence := fs.String("evidence", "", "the evidence directory")
	series := fs.Int("series", 1, "the series of three attempts")
	attempt := fs.Int("attempt", 1, "the attempt of the series, 1 to 3")
	seed := fs.Uint64("seed", 0, "the seed of the variants' order and of a G2 install's blocks and sets; 0 draws one")
	purpose := fs.String("purpose", "check", "the runs' purpose: formal or check")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	i := slices.IndexFunc(cases, func(c g3.Case) bool { return c.ID == fs.Arg(0) })
	var c g3.Case
	if i >= 0 {
		c = cases[i]
	}
	kindCase, labCase := *env == "kind" && c.Driver != "", *env == "lab" && c.LabDriver != "" && *stage != ""
	if labCase {
		c = c.OnLab()
	}
	if !kindCase && !labCase || *evidence == "" || *purpose != "formal" && *purpose != "check" {
		_, _ = fmt.Fprintln(stderr, "usage: run -env=kind|lab -evidence=DIR [-series=S -attempt=N -seed=SEED -purpose=check|formal]"+
			" [-stage=STAGE -lab-state=DIR -dry-run -keep-failed -preflight] CASE [VARIANT...]")
		return 2
	}
	if *keepFailed && (!labCase || *purpose == "formal") {
		_, _ = fmt.Fprintln(stderr, "-keep-failed is for a check on the lab")
		return 2
	}
	if *preflight && !labCase {
		_, _ = fmt.Fprintln(stderr, "-preflight is for the lab")
		return 2
	}
	// The drivers and g3.sh run in the repository, not here.
	dirs := []*string{evidence}
	if labCase {
		dirs = append(dirs, stage)
	}
	for _, d := range dirs {
		abs, err := filepath.Abs(*d)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		*d = abs
	}
	a, err := newAttempt(c, fs.Args()[1:], *series, *attempt, runjson.Purpose(*purpose), runjson.Environment(*env))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	// git prints the root, then HEAD.
	out, err := kind.Command(".", "git", "rev-parse", "--show-toplevel", "HEAD")
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	rn := &g3.Runner{}
	rn.Root, rn.Head, _ = strings.Cut(strings.TrimSpace(string(out)), "\n")
	dir := filepath.Join(*evidence, c.ID)
	if labCase {
		home, _ := os.UserHomeDir()
		// g3.sh and the drivers run in the repository, not here.
		state, err := filepath.Abs(cmp.Or(*labState, os.Getenv("LAB_STATE"), filepath.Join(home, "dra-voip-lab")))
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		l := newLabRun(rn.Root, state, *stage, c)
		l.needsPreflight, l.keepFailed = *preflight || *purpose == "formal", *keepFailed
		if *dry {
			l.dry = stdout
			if *seed != 0 {
				a.Variants = g1.Order(a.Variants, *seed)
			}
			return status(g1.Summary{Verdict: "PASS"}, dryRun(ctx, l, c, a, *seed, dir))
		}
		if err := l.kept(); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		// An attempt that preflight refuses writes no plan.
		if l.needsPreflight {
			if err := l.preflight(ctx, c); err != nil {
				_, _ = fmt.Fprintln(stderr, "a formal attempt needs:", err)
				return 1
			}
			// Another attempt may have kept the lab since.
			if err := l.kept(); err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				return 1
			}
		}
		kc, err := l.kubeconfig()
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		rn.Env = []string{"KUBECONFIG=" + kc, "LAB_STATE=" + l.state, "STAGE=" + l.stage}
		rn.Setup, rn.Look, rn.Files = l.setup, l.look, l.files
		rn.StopFailed = l.keepFailed
		return runAttempt(ctx, rn, c, a, *seed, dir, stdout, stderr, func(failed bool) error { return l.finish(ctx, stdout, dir, failed) })
	}
	k, drivers := newKindRun(rn.Root, c)
	rn.Env, rn.Look = drivers, k.look
	return runAttempt(ctx, rn, c, a, *seed, dir, stdout, stderr, func(bool) error { return nil })
}

// runAttempt has rn run attempt a of c in dir and then calls finish, with
// whether it ran without an error and is not PASS. It prints the verdict of
// each case in Also and then the attempt's, and returns the exit status, 0
// only when all are PASS.
func runAttempt(ctx context.Context, rn *g3.Runner, c g3.Case, a g1.Attempt, seed uint64, dir string, stdout, stderr io.Writer, finish func(failed bool) error) int {
	var sums []g1.Summary
	rn.Also = func(s g1.Summary) { sums = append(sums, s) }
	sum, err := rn.Run(ctx, c, a, seed, dir)
	err = errors.Join(err, finish(err == nil && sum.Verdict != "PASS"))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
	}
	sum.CaseID = c.ID // a refused attempt has no summary
	code := 0
	for _, s := range append(sums, sum) {
		_, _ = fmt.Fprintf(stdout, "%s series %d attempt %d: %s %q\n", s.CaseID, s.Series, s.Attempt, s.Verdict, s.Reasons)
		code = max(code, status(s, err))
	}
	return code
}

// dryRun prints the steps of attempt a of c on the lab under seed, l.dry
// set, in the order a lists its variants, and runs none of them.
func dryRun(ctx context.Context, l *labRun, c g3.Case, a g1.Attempt, seed uint64, dir string) error {
	var errs []error
	for _, name := range a.Variants {
		v := c.Variants[slices.IndexFunc(c.Variants, func(v g3.Variant) bool { return v.Name == name })]
		vdir := filepath.Join(dir, name)
		r := a.Start(name, runjson.Seed{Value: seed}, "")
		errs = append(errs, l.setup(ctx, &r, vdir))
		_, err := fmt.Fprintln(l.dry, strings.Join(slices.Concat(v.Env, []string{cmp.Or(v.Driver, c.LabDriver), vdir}), " "))
		errs = append(errs, err, l.look(ctx, nil, vdir))
	}
	return errors.Join(append(errs, l.end(ctx, dir))...)
}

// newAttempt is the attempt of c that runs the variants named, which c
// must have, or all of them. A formal attempt runs them all, so that its
// verdict is the case's, and only on the lab: runs on kind are checks.
func newAttempt(c g3.Case, named []string, series, attempt int, purpose runjson.Purpose, env runjson.Environment) (g1.Attempt, error) {
	a := g1.Attempt{CaseID: c.ID, Series: series, Attempt: attempt, Variants: named, Purpose: purpose, Environment: env}
	if purpose == "formal" {
		if env != "lab" {
			return a, fmt.Errorf("a formal attempt of %s runs on the lab, not %s", c.ID, env)
		}
		if len(named) > 0 {
			return a, fmt.Errorf("a formal attempt of %s runs all its variants, not %q", c.ID, named)
		}
		a.Role = "formal"
	}
	for _, v := range named {
		if !slices.ContainsFunc(c.Variants, func(cv g3.Variant) bool { return cv.Name == v }) {
			return a, fmt.Errorf("%s has no variant %q on %s", c.ID, v, env)
		}
	}
	if len(named) == 0 {
		for _, v := range c.Variants {
			a.Variants = append(a.Variants, v.Name)
		}
	}
	return a, nil
}

// status is the command's exit status: 0 for an attempt that ran and is
// PASS, else 1.
func status(sum g1.Summary, err error) int {
	if err != nil || sum.Verdict != "PASS" {
		return 1
	}
	return 0
}
