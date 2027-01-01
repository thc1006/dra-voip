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
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// Kamailio's Pod is kN after N helms that succeeded, and kubectl logs -f of
// it ends with it. relay-4 takes the third of the last calls.
const upgradeKubectl = `n() { echo >>"$LAB_STATE/$1"; wc -l <"$LAB_STATE/$1"; }
k() { echo "k$(cat "$LAB_STATE/helms" 2>/dev/null | wc -l)"; }
case "$*" in
*"logs -n kamailio kamailio-pod "*) now=$(k); echo "log of $now"; while [ "$(k)" = "$now" ]; do sleep 0.05; done ;;
*"get pods -n kamailio"*jsonpath*) echo kamailio-pod ;;
*"get pods -n kamailio"*) echo '{"items": [{"metadata": {"uid": "'$(k)'"}, "status": {"containerStatuses": [{"name": "kamailio", "restartCount": 0, "containerID": "c1"}]}}]}' ;;
*"get pod -n kamailio kamailio-pod"*) ;;
*"logs -n voip-ns1 relay-4 -c relay"*) [ "$(n last)" -lt 3 ] || printf 'Confirmed peer address\n%.0s' 1 2 3 4 ;;
*"logs -n voip-ns2 relay-2.2 -c relay"*) ;;
*"logs -n voip-ns1 relay-1 -c relay"*) printf 'Confirmed peer address\n%.0s' $(seq $((4 * $(n media)))) ;;
*"get controlterm kamailio-0 -o jsonpath"*) echo i1 ;;
*"get controlterm kamailio-0 -o json"*) echo '{"spec": {"term": 1}, "status": {"fenceAck": {"term": 1}, "admission": "Open", "incarnation": "i1"}}' ;;
*"name=dra-voip-node --field-selector spec.nodeName=worker-b -o name"*) echo pod/node-b ;;
*"logs -n dra-voip-system pod/node-b --all-containers"*) echo "log at $(k)" ;;
*setauthorities*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched", "incarnation": "i1"}}]}' ;;
*"pod relay-4 -o json") echo '{"status": {"conditions": [{"type": "Ready", "status": "True"}]}}' ;;
*resourceClaimStatuses*) echo claim ;;
*"resourceclaim -o json claim"*) echo '{"metadata": {"name": "claim", "uid": "u1"}, "status": {"allocation": {}}}' ;;
*"get -n voip-ns2 pod relay-2 -o json"*) echo '{"spec": {"nodeName": "worker-b"}}' ;;
*InternalIP*) echo 10.78.0.11 ;;
*"get nodes worker-a --watch"*) echo '{"type": "ADDED", "object": {"metadata": {"name": "worker-a", "uid": "a", "resourceVersion": "7"}}}'; exec sleep 60 ;;
*"get nodes worker-a -o json"*) echo '{"metadata": {"name": "worker-a", "uid": "a", "resourceVersion": "7"}}' ;;
*"create -f -"*) jq -c . >>"$LAB_STATE/calls" ;;
*"get pods -A -o json"*) echo '{"items": [{"metadata": {"namespace": "voip-ns1", "name": "relay-1", "uid": "p1"}, "spec": {"nodeName": "worker-a"},
  "status": {"containerStatuses": [{"name": "relay", "imageID": "e1", "containerID": "containerd://c1", "state": {"running": {}}}]}}]}' ;;
*"kamcmd pv.shvGet ngf"*) echo "value: strict-source" ;;
*) echo '{}' ;;
esac
`

// upgradeRun is a run of upgradelab.sh with fakes.
type upgradeRun struct {
	stage, out string
	calls      string // the fakes' arguments
	printed    []byte
	err        error
}

// file returns what the run wrote to name, or nothing.
func (r upgradeRun) file(name string) string {
	b, _ := os.ReadFile(filepath.Join(r.out, name))
	return string(b)
}

// upgradeLab returns upgradelab.sh with waits of 1 s and kubectl, and with a
// helm that fails for the chart called fails, and the file of the fakes'
// arguments.
func upgradeLab(t *testing.T, kubectl, fails string) (r upgradeRun, cmd *exec.Cmd, log string) {
	t.Helper()
	env, log := labfake.Lab(t, kubectl)
	state := strings.TrimPrefix(env[1], "LAB_STATE=")
	r.stage = strings.TrimPrefix(env[2], "STAGE=")
	bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator), 2)[0]
	root := filepath.Join("..", "..", "..", "..", "..")
	base, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	images := func(tag string) (s, list string) {
		for v, n := range map[string]string{"NODE": "dra-voip-node", "CONTROLLER": "voip-controller", "RELAY": "voip-relay", "EXECUTOR": "voip-kamailio-executor"} {
			s += v + "=localhost/dra-voip/" + n + ":" + tag + "\n"
			list += "localhost/dra-voip/" + n + ":" + tag + " sha256:" + tag + "\n"
		}
		return s, list
	}
	oldEnv, oldList := images("old")
	newEnv, newList := images("new")
	r.out = t.TempDir()
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "builds", "b1", "needs-revert"): `{"schema": 1, "runID": "g3-upgrade"}`,
		filepath.Join(r.stage, "commit-base"):                string(base),
		filepath.Join(r.stage, "images-base.env"):            oldEnv,
		filepath.Join(r.stage, "chart-base", "values.yaml"):  "kamailio:\n  strictSource: true\n",
		filepath.Join(r.stage, "images.env"):                 newEnv,
		filepath.Join(r.out, "images-worker-a.txt"):          oldList + newList,
		filepath.Join(r.out, "images-cp.txt"):                oldList + newList,
		filepath.Join(r.stage, "bin", "g0run"):               "#!/bin/sh\necho \"g0run $*\" >>" + log + "\n",
		filepath.Join(bin, "helm"):                           "#!/bin/sh\necho \"helm $*\" >>" + log + "\n[ \"$1\" = upgrade ] || exit 0\ncase \"$*\" in *'/" + cmp.Or(fails, "none") + " '*) exit 1 ;; esac\necho >>\"$LAB_STATE/helms\"\n",
		filepath.Join(bin, "ssh"): "#!/bin/bash\necho \"ssh ${@: -1}\" >>" + log + "\ncat >/dev/null\n" +
			"[[ ${@: -1} != 'sudo bash -s' ]] || echo 'rtpengine --foreground'\n",
		filepath.Join(bin, "timeout"): "#!/bin/sh\necho \"timeout $*\" >>" + log + "\nexec /usr/bin/timeout \"$@\"\n",
	})
	cmd = exec.Command(filepath.Join(root, "test", "e2e", "g3", "upgradelab.sh"), r.out)
	cmd.Env = append(append(os.Environ(), env...), "UPGRADE_SETTLE=0", "UPGRADE_WAIT=1")
	return r, cmd, log
}

func runUpgradeLab(t *testing.T, kubectl, fails string) upgradeRun {
	t.Helper()
	r, cmd, log := upgradeLab(t, kubectl, fails)
	r.printed, r.err = cmd.CombinedOutput()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	r.calls = string(b)
	return r
}

// upgradelab.sh upgrades the base's release to the stage's, upgrades it
// back to the older chart and to the stage's again, each during a call whose
// cluster and media flags it keeps, with the log of each Kamailio Pod that a
// step replaced, and then calls until one goes through a relay of the new build.
func TestUpgradeLabDriver(t *testing.T) {
	t.Parallel()
	for _, fails := range []string{"", "chart-base"} {
		t.Run("fails "+fails, func(t *testing.T) {
			t.Parallel()
			r := runUpgradeLab(t, upgradeKubectl, fails)
			if (r.err != nil) != (fails != "") || fails != "" && !bytes.Contains(r.printed, []byte("a helm step failed")) {
				t.Fatalf("upgradelab.sh: %v\n%s", r.err, r.printed)
			}
			const upgrade = "--set images.node=localhost/dra-voip/dra-voip-node@sha256:new --set images.controller=localhost/dra-voip/voip-controller@sha256:new" +
				" --set relay.image=localhost/dra-voip/voip-relay@sha256:new --set images.executor=localhost/dra-voip/voip-kamailio-executor@sha256:new"
			want := []string{`"name":"relay-1"`, "kill --signal STOP kubelet", `"name":"relay-2"`, "/tmp/prepare -unprepare", "kill --signal CONT kubelet",
				"dra-voip-crds -f " + r.stage + "/chart/crds/", "helm upgrade dra-voip " + r.stage + "/chart", upgrade, "helm upgrade dra-voip " + r.stage + "/chart-base --reset-values -f " + r.out + "/base-values.yaml", "dra-voip-crds -f " + r.stage + "/chart/crds/",
				"helm upgrade dra-voip " + r.stage + "/chart ", upgrade, `"name":"relay-4"`, "-out " + r.out + "/call-last-1 ", "-out " + r.out + "/call-last-3 "}
			if !labfake.InOrder(r.calls, want) {
				t.Errorf("the steps are not %q in order:\n%s", want, r.calls)
			}
			if n := strings.Count(r.calls, "--field-manager=dra-voip-crds"); n != 2 {
				t.Errorf("the CRDs were applied %d times, want once for each upgrade", n)
			}
			// Only the calls that a step crosses name the older g2.cfg.
			var sides []string
			for l := range strings.Lines(r.calls) {
				if side, ok := strings.CutPrefix(l, "g0run lab m01 -g2cfg-"); ok {
					side, rest, _ := strings.Cut(side, " "+r.stage+"/chart-base/files/g2.cfg ")
					_, name, _ := strings.Cut(rest, "/call-")
					sides = append(sides, side+" "+strings.Fields(name)[0])
				}
			}
			if want := []string{"from upgrade", "to rollback", "from upgrade-2"}; !slices.Equal(sides, want) {
				t.Errorf("the calls with the older g2.cfg: %q, want %q", sides, want)
			}
			pods := "k0 k1 whole\nk1 k2 whole\nk2 k3 whole\n"
			if fails != "" {
				pods = "k0 k1 whole\nk1 k2 whole\n" // the step that failed kept k1
			}
			for f, want := range map[string]string{
				"digests-base.txt":              "localhost/dra-voip/dra-voip-node@sha256:old\nlocalhost/dra-voip/voip-controller@sha256:old\n",
				"digests.txt":                   "localhost/dra-voip/dra-voip-node@sha256:new\nlocalhost/dra-voip/voip-controller@sha256:new\n",
				"media-before/argv.txt":         "voip-ns1/relay-1 p1 e1 rtpengine --foreground\n",
				"media-rollback/argv.txt":       "voip-ns1/relay-1 p1 e1 rtpengine --foreground\n",
				"media-upgrade-2/argv.txt":      "voip-ns1/relay-1 p1 e1 rtpengine --foreground\n",
				"media-relay-4/argv.txt":        "voip-ns1/relay-1 p1 e1 rtpengine --foreground\n",
				"media-upgrade/offer-flags.txt": "k1 0 c1 -\nvalue: strict-source\n",
				"node-before.log":               "log at k0\n",
				"helm-upgrade-rc.txt":           "0\n",
				"last-call":                     "last-3\n",
				"kamailio-pods.txt":             pods,
				"kamailio-pods/k0.log":          "log of k0\n",
				"kamailio-pods/k1.log":          "log of k1\n",
			} {
				if got := r.file(f); !strings.HasPrefix(got, want) {
					t.Errorf("%s is %q, want it to start with %q", f, got, want)
				}
			}
			// The fakes' cluster is empty, so only the images are checked.
			obs, err := g3.JudgeUpgrade(r.out)
			if err != nil || len(obs) == 0 || strings.Contains(fmt.Sprint(obs), "digests") {
				t.Errorf("JudgeUpgrade() = %+v, %v, want the images of both builds read", obs, err)
			}
			for _, step := range []string{"before", "upgrade", "rollback", "upgrade-2"} {
				for _, f := range []string{"relays", "ledgers", "relayobjects", "resourceclaims", "relayepochs", "resourceslices", "blockquarantines", "values"} {
					if _, err := os.Stat(filepath.Join(r.out, f+"-"+step+".json")); err != nil {
						t.Error(err)
					}
				}
			}
		})
	}
}

// With UPGRADE_STRICT both upgrades turn strict-source on, and the rollback
// leaves it to the install's values.
func TestUpgradeLabDriverStrict(t *testing.T) {
	t.Parallel()
	for strict, want := range map[string][]bool{"": {false, false, false}, "1": {true, false, true}} {
		t.Run("UPGRADE_STRICT="+strict, func(t *testing.T) {
			t.Parallel()
			_, cmd, log := upgradeLab(t, upgradeKubectl, "")
			cmd.Env = append(cmd.Env, "UPGRADE_STRICT="+strict)
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("upgradelab.sh: %v\n%s", err, b)
			}
			b, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			var got []bool
			for l := range strings.Lines(string(b)) {
				if strings.HasPrefix(l, "helm upgrade ") {
					got = append(got, strings.Contains(l, " --set kamailio.strictSource=true "))
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("the upgrade, rollback and upgrade-2 set strict-source: %v, want %v", got, want)
			}
		})
	}
}

// Both upgrades turn port-latching off when the older chart has no value for it.
func TestUpgradeLabDriverPortLatching(t *testing.T) {
	t.Parallel()
	for values, want := range map[string]int{"kamailio:\n  strictSource: true\n": 2, "kamailio:\n  portLatching: true\n": 0} {
		r, cmd, log := upgradeLab(t, upgradeKubectl, "")
		labfake.WriteFiles(t, map[string]string{filepath.Join(r.stage, "chart-base", "values.yaml"): values})
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("upgradelab.sh: %v\n%s", err, b)
		}
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(b), " --set kamailio.portLatching=false"); n != want {
			t.Errorf("older values %q: %d steps turn port-latching off, want %d", values, n, want)
		}
	}
}

// A wait for the product that ran its whole time is named in late.txt, but
// not when the API server does not answer after it. One for relay-4 leaves a
// whole watch of worker-a, which the judge needs to fail a relay-4 that is
// not Ready.
func TestUpgradeLabDriverLate(t *testing.T) {
	t.Parallel()
	const (
		setAgain  = `*"get controlterm kamailio-0 -o jsonpath"*) echo i1 ;;`
		ready     = `*"pod relay-4 -o json") echo '{"status": {"conditions": [{"type": "Ready", "status": "True"}]}}' ;;`
		claim     = `*resourceClaimStatuses*) echo claim ;;`
		called    = `[ "$(n last)" -lt 3 ]`
		sets      = `*setauthorities*) `
		noRelay4  = `*"pod relay-4 -o json") : >"$LAB_STATE/late"; echo '{}' ;;`
		newClaim4 = `*"pod relay-4"*resourceClaimStatuses*) echo none ;;` + "\n"
	)
	for _, tc := range []struct {
		name  string
		edits []string // of upgradeKubectl: old, new, old, new
		late  string
		says  string
	}{
		{"set", []string{setAgain, `*"get controlterm kamailio-0 -o jsonpath"*) [ "$(k)" = k0 ] && echo i1 || echo i2 ;;`}, "set-upgrade\n", "did not set every relay again"},
		{"Ready", []string{ready, noRelay4}, "relay-4-ready\n", "relay-4 is not Ready"},
		{"candidate", []string{claim, newClaim4 + claim}, "relay-4-candidate\n", "relay-4 is no candidate"},
		{"calls", []string{called, `[ "$(n last)" -lt 99 ]`}, "relay-4-calls\n", "none of 20 calls went through relay-4"},
		{"no API server", []string{ready, noRelay4, sets, sets + `[ ! -e "$LAB_STATE/late" ] || exit 1; `}, "", "the API server does not answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for i := 0; i < len(tc.edits); i += 2 {
				if strings.Count(upgradeKubectl, tc.edits[i]) != 1 {
					t.Fatalf("upgradeKubectl does not have %q once", tc.edits[i])
				}
			}
			r := runUpgradeLab(t, strings.NewReplacer(tc.edits...).Replace(upgradeKubectl), "")
			if got := r.file("late.txt"); r.err == nil || got != tc.late || !bytes.Contains(r.printed, []byte(tc.says)) {
				t.Errorf("late.txt is %q, want %q; upgradelab.sh: %v, want %q\n%s", got, tc.late, r.err, tc.says, r.printed)
			}
			if _, err := os.Stat(filepath.Join(r.out, "nodes-whole")); strings.HasPrefix(tc.late, "relay-4") && err != nil {
				t.Errorf("the watch of worker-a is not whole: %v\n%s", err, r.printed)
			}
			if got := r.file("last-call"); got != "" {
				t.Errorf("last-call is %q, want none", got)
			}
			if got := r.file("kamailio-pods/k0.log"); got != "log of k0\n" {
				t.Errorf("kamailio-pods/k0.log is %q", got)
			}
		})
	}
}

// A call that gets no media after the first step runs to its end, so that the
// judge has its run.json.
func TestUpgradeLabDriverNoMedia(t *testing.T) {
	t.Parallel()
	const media, epochs = `$(seq $((4 * $(n media))))`, `*"get controlterm kamailio-0 -o jsonpath"*)`
	kubectl := strings.NewReplacer(media, `$([ "$(k)" != k0 ] || seq $((4 * $(n media))))`,
		epochs, `*"get relayepochs -o json"*) [ "$(k)" = k0 ] || sleep 4; echo '{}' ;;`+"\n"+epochs).Replace(upgradeKubectl)
	r := runUpgradeLab(t, kubectl, "")
	if got := r.file("call-rollback.exit"); r.err == nil || got != "0\n" || !bytes.Contains(r.printed, []byte("reached no relay for the rollback")) {
		t.Errorf("call-rollback.exit is %q; upgradelab.sh: %v\n%s", got, r.err, r.printed)
	}
}

// g0run waits up to 15 min for the VMs' clocks before it places the call, and
// the reader of Kamailio's log, which starts before that, outlasts the step.
func TestUpgradeLabDriverClockWait(t *testing.T) {
	t.Parallel()
	const media = `$(seq $((4 * $(n media))))`
	r, cmd, log := upgradeLab(t, strings.Replace(upgradeKubectl, media, `$(m=$(n media); [ "$m" -lt 27 ] || seq $((4 * m)))`, 1), "")
	// Until the first helm the driver's clock gains 40 s between two looks at
	// relay-1, so the 27th, the first with media, is 1000 s after the call's start.
	env := filepath.Join(t.TempDir(), "sleep.sh")
	labfake.WriteFiles(t, map[string]string{
		env:                                    "sleep() { command sleep 0.02; [[ -e $LAB_STATE/helms ]] || SECONDS=$((SECONDS + 20 * $1)); }\n",
		filepath.Join(r.stage, "bin", "g0run"): "#!/bin/sh\nuntil [ \"$(wc -l <\"$LAB_STATE/media\")\" -ge 27 ]; do sleep 0.1; done\n",
	})
	cmd.Env = append(cmd.Env, "BASH_ENV="+env)
	b, err := cmd.CombinedOutput()
	if got := r.file("helm-upgrade-rc.txt"); err != nil || got != "0\n" {
		t.Errorf("helm-upgrade-rc.txt is %q, want 0; upgradelab.sh: %v\n%s", got, err, b)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	const least = 1080 + 30 + 150 // the waits for the media and for the log, and helm's
	var limit int
	_, reader, _ := strings.Cut(string(calls), "timeout --foreground ")
	if _, err := fmt.Sscan(reader, &limit); err != nil || limit < least {
		t.Errorf("the reader of Kamailio's log has %d s, %v; want at least %d", limit, err, least)
	}
}

// The log of a Pod that may still be there, or that restarted, is cut.
func TestUpgradeLabDriverLogCut(t *testing.T) {
	t.Parallel()
	const gone, once = `*"get pod -n kamailio kamailio-pod"*) `, `"restartCount": 0`
	for name, edit := range map[string][2]string{"not read": {gone, gone + "exit 1 "}, "still there": {gone, gone + `echo "k$(($(wc -l <"$LAB_STATE/helms") - 1)) " `},
		"restarted": {once, `"restartCount": 1`}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := runUpgradeLab(t, strings.Replace(upgradeKubectl, edit[0], edit[1], 1), "")
			if got, want := r.file("kamailio-pods.txt"), "k0 k1 cut\nk1 k2 cut\nk2 k3 cut\n"; r.err != nil || got != want {
				t.Errorf("kamailio-pods.txt is %q, want %q; upgradelab.sh: %v\n%s", got, want, r.err, r.printed)
			}
		})
	}
}

// A step waits for its own reader of Kamailio's log, also when the step
// before kept the Pod.
func TestUpgradeLabDriverLateReader(t *testing.T) {
	t.Parallel()
	const pod, logs = `*"get pods -n kamailio"*jsonpath*) `, `*"logs -n kamailio kamailio-pod "*) `
	for _, tc := range []struct{ name, late, fails, want string }{
		{"finds the Pod late", pod, "", "k0 k1 whole\nk1 k2 whole\nk2 k3 whole\n"},
		{"finds the Pod late, after a failed step", pod, "chart-base", "k0 k1 whole\nk1 k2 whole\n"},
		{"reads late", logs, "", "k0 k1 whole\nk1 k2 whole\nk2 k3 whole\n"},
		{"reads late, after a failed step", logs, "chart-base", "k0 k1 whole\nk1 k2 whole\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := runUpgradeLab(t, strings.Replace(upgradeKubectl, tc.late, tc.late+"sleep 3; ", 1), tc.fails)
			if got := r.file("kamailio-pods.txt"); (r.err != nil) != (tc.fails != "") || got != tc.want {
				t.Errorf("kamailio-pods.txt is %q, want %q; upgradelab.sh: %v\n%s", got, tc.want, r.err, r.printed)
			}
		})
	}
}

// A log that no reader gets is cut, and the steps go on.
func TestUpgradeLabDriverNoLog(t *testing.T) {
	t.Parallel()
	r, cmd, _ := upgradeLab(t, strings.Replace(upgradeKubectl, `echo "log of $now"`, ":", 1), "")
	cmd.Env = append(cmd.Env, "UPGRADE_LOG_WAIT=1")
	b, err := cmd.CombinedOutput()
	if got, want := r.file("kamailio-pods.txt"), "k0 k1 cut\nk1 k2 cut\nk2 k3 cut\n"; err != nil || got != want {
		t.Errorf("kamailio-pods.txt is %q, want %q; upgradelab.sh: %v\n%s", got, want, err, b)
	}
}

// A run canceled during a step leaves no process with the lab lock, which
// the runner needs to revert the lab.
func TestUpgradeLabDriverCanceled(t *testing.T) {
	t.Parallel()
	const crds = `*dra-voip-crds*) : >"$LAB_STATE/step"; sleep 60 ;;` + "\n"
	r, cmd, log := upgradeLab(t, strings.Replace(upgradeKubectl, `*InternalIP*)`, crds+`*InternalIP*)`, 1), "")
	name := filepath.Join(t.TempDir(), "lock")
	lock, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	cmd.ExtraFiles, cmd.SysProcAttr = []*os.File{lock}, &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = lock.Close() // the driver has it now
	within := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(60 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) { //nolint:forbidigo // poll interval
			if time.Now().After(end) {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				t.Fatalf("%s: not within 60 s", what)
			}
		}
	}
	within("the first step", func() bool {
		_, err := os.Stat(filepath.Join(filepath.Dir(log), "step"))
		return err == nil && r.file("kamailio-pods/k0.log") != ""
	})
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Error("the canceled driver exited with 0")
	}
	again, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	within("the lab lock", func() bool { return syscall.Flock(int(again.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil })
}

// The first of the last calls that fails is the last one.
func TestUpgradeLabDriverLastCallFails(t *testing.T) {
	t.Parallel()
	r, cmd, _ := upgradeLab(t, upgradeKubectl, "")
	g0run := filepath.Join(r.stage, "bin", "g0run")
	labfake.WriteFiles(t, map[string]string{g0run: "#!/bin/sh\ncase \"$*\" in *call-last-*) exit 1 ;; esac\n"})
	if b, err := cmd.CombinedOutput(); err != nil || r.file("last-call") != "last-1\n" {
		t.Errorf("last-call is %q, want last-1; upgradelab.sh: %v\n%s", r.file("last-call"), err, b)
	}
}
