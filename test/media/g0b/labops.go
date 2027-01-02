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

package g0b

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// RunM01 runs call c on the lab in rc.Dir, which it claims for rc.RunID,
// as the smoke M01 or, with rc.Item, as that item's variant of it, in the
// order of the plan: gates on local state and leftovers, monitors,
// the other gates, probes and the pre-run clock check, the needs-revert
// mark and the run count, inputs to the VMs, captures, relays and
// Kamailio, the images, the call, the outputs, the probes' tail, the
// captures, the lab after the run, End, the monitors, the teardown and
// the verdict. Whatever stops it, what was started is stopped and every
// record is written. It returns an error only when no record could be.
func RunM01(ctx context.Context, d Deps, rc RunContext, c g0a.Call) (Session, error) {
	return runM01(ctx, labOps{d}, d, rc, c)
}

// labOps are the steps of a run on the lab itself.
type labOps struct{ d Deps }

func (o labOps) now() time.Time { return o.d.Now() }

func (o labOps) preCheck(ctx context.Context, rc RunContext) ([]string, error) {
	return PreCheck(ctx, o.d, rc)
}

func (o labOps) startMonitors(ctx context.Context, rc RunContext) (monitorSet, error) {
	m, err := StartMonitors(ctx, o.d, rc)
	if m == nil {
		return nil, err
	}
	return m, err
}

func (o labOps) preRun(ctx context.Context, rc RunContext) (GateResult, error) {
	return PreRun(ctx, o.d, rc)
}

func (o labOps) startProbes(ctx context.Context, rc RunContext) (probeSet, error) {
	p, err := StartProbes(ctx, o.d, rc)
	if p == nil {
		return nil, err
	}
	return p, err
}

func (o labOps) markNeedsRevert(runID string) error {
	if o.d.G2Mark != "" {
		return nil
	}
	return labctl.MarkNeedsRevert(o.d.StateDir, o.d.Build.BuildID,
		labctl.NeedsRevert{Schema: 1, RunID: runID, Reason: "run-in-progress", At: o.d.Now().UTC()})
}

func (o labOps) bumpRunCount() error { return bumpRunCount(o.d) }

// kubeConfigs are the kubelet's and containerd's config files on a node
// of the lab's cluster.
var kubeConfigs = []string{"/var/lib/kubelet/config.yaml", "/etc/containerd/config.toml"}

// systemdCgroupFile is where a run keeps, by node, whether runc uses
// systemd cgroups, as containerd says.
const systemdCgroupFile = "lab/systemd-cgroup.json"

// clusterNodes are the lab VMs of the cluster; the UAs run in podman,
// outside it.
func clusterNodes(l lab.Lab) []string {
	var out []string
	for _, v := range l.VMs {
		if v.Role != lab.RoleUA {
			out = append(out, v.Name)
		}
	}
	return out
}

// recordBuild keeps in rc.Dir what run.json says the run ran with: the
// build inputs of our images, the version of the tcpdump that the capture
// runs as root, the SHA-256 of the kubelet and containerd configs of each
// node, whether runc uses systemd cgroups there, and, when the workload
// started, what kamailio -c says of the config in the running Kamailio,
// which the config reads rest on.
func (o labOps) recordBuild(ctx context.Context, rc RunContext, workload bool) error {
	err := copyBuildInputs(o.d, rc.Dir)
	out, terr := o.d.sudo(ctx, "tcpdump", "--version")
	if terr == nil {
		terr = os.WriteFile(filepath.Join(rc.Dir, "lab", "tcpdump-version.txt"), out, 0o600)
	}
	err = errors.Join(err, terr)
	var sums []byte
	cgroups := map[string]bool{}
	for _, node := range clusterNodes(o.d.Lab) {
		b, verr := o.d.vm(ctx, node, slices.Concat([]string{"sudo", "-n", "sha256sum", "--"}, kubeConfigs)...)
		for l := range strings.Lines(string(b)) {
			sums = append(sums, node+" "+l...)
		}
		dump, derr := o.d.vm(ctx, node, "sudo", "-n", "containerd", "config", "dump")
		if derr == nil {
			cgroups[node] = labctl.SystemdCgroup(string(dump))
		}
		err = errors.Join(err, verr, derr)
	}
	err = errors.Join(err, lab.WriteRecord(filepath.Join(rc.Dir, systemdCgroupFile), cgroups))
	if werr := os.WriteFile(filepath.Join(rc.Dir, "lab", "kube-configs.sha256"), sums, 0o600); err == nil {
		err = werr
	}
	if !workload {
		return err
	}
	cfg, gerr := o.readKamailioCfg(ctx, rc, "end")
	err = errors.Join(err, gerr)
	if o.d.G2 {
		// The run keeps the g2.cfg that the chart's Kamailio runs.
		if gerr == nil {
			err = errors.Join(err, os.WriteFile(filepath.Join(rc.Dir, g0a.G2Cfg), cfg, 0o600))
		}
		// Kamailio's sets come from the SetAuthorities.
		sets, serr := o.kubectl(ctx, nil, "get", "setauthorities", "-o", "json")
		if serr == nil {
			serr = os.WriteFile(filepath.Join(rc.Dir, g2Sets), sets, 0o600)
		}
		err = errors.Join(err, serr, lab.WriteRecord(filepath.Join(rc.Dir, ownTopologyFile), o.d.Topology))
	}
	return errors.Join(err, o.checkKamailioCfg(ctx, rc, g0a.KamailioCheckLog))
}

// checkKamailioCfg writes to log what kamailio -c says of the config in the
// running Kamailio.
func (o labOps) checkKamailioCfg(ctx context.Context, rc RunContext, log string) error {
	cp, err := o.cp()
	if err != nil {
		return err
	}
	argv := slices.Concat(kubectl, []string{"exec", "-n", "kube-system", "kamailio-cp", "-c", "kamailio", "--", "kamailio"}, g0a.KamailioArgs(true))
	if o.d.G2 {
		argv = slices.Concat(kubectl, []string{"exec", "-n", "kamailio", "deploy/kamailio", "-c", "kamailio", "--", "kamailio", "-c", "-f", g2Cfg, "-M", "16"})
	}
	stdout, stderr, err := onVM(ctx, o.d.Exec, o.d.SSH, cp.Mgmt, nil, argv...)
	werr := os.WriteFile(filepath.Join(rc.Dir, log), []byte(g0a.MaskText(rc.Dir, string(stdout)+string(stderr))), 0o600)
	return errors.Join(err, werr)
}

// keepReverted copies rc.Reverted into the run's directory, if the driver
// has reverted a worker by now.
func keepReverted(rc RunContext) error {
	if rc.Reverted == "" {
		return nil
	}
	b, err := os.ReadFile(rc.Reverted)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(rc.Dir, revertedFile), b, 0o600)
	}
	return err
}

// writeRunJSON writes the run.json of run s, which must validate; the
// error is one line, for the verdict.
func (o labOps) writeRunJSON(rc RunContext, s Session, c g0a.Call) error {
	err := keepReverted(rc)
	var r runjson.Run
	if err == nil {
		r, err = Evidence(s, o.d, rc, c)
	}
	if err == nil {
		err = judgeUnobserved(&r, rc)
	}
	if err == nil {
		err = g0a.WriteRunJSON(rc.Dir, r)
	}
	if err != nil {
		return fmt.Errorf("run.json not written: %s", strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	return nil
}

func (o labOps) clearNeedsRevert(runID string) error {
	if o.d.G2Mark != "" {
		return nil
	}
	return labctl.ClearNeedsRevert(o.d.StateDir, o.d.Build.BuildID, runID)
}

func (o labOps) postRun(ctx context.Context, rc RunContext, before GateResult) (After, error) {
	return PostRun(ctx, o.d, rc, before)
}

func (o labOps) analyze(rc RunContext, c g0a.Call) []g0a.Check {
	t := o.d.Topology
	if o.d.G2 {
		var err error
		if t, err = chosenTopology(rc.Dir, t, c); err != nil {
			return []g0a.Check{{Name: "chosen relay", Err: err}}
		}
	}
	return g0a.MaskPaths(rc.Dir, g0a.Analyze(rc.Dir, t, c))
}

// chooseRelay writes, on the G2 path, the topology with the relay
// Kamailio chose for each call of the run.
func (o labOps) chooseRelay(rc RunContext, c g0a.Call) error {
	if !o.d.G2 {
		return nil
	}
	_, err := chosenTopology(rc.Dir, o.d.Topology, rc.Item.calls(c)...)
	return err
}

// blockOnPick is step tm of call c in run rc, a port block on the G2 path
// with the media ports of the relay Kamailio chose, which the run records,
// in place of those of the caller's set; any other step as it is.
func (o labOps) blockOnPick(rc RunContext, c g0a.Call, tm g0a.Timed) (g0a.Timed, error) {
	if !o.d.G2 || tm.Kind != "port-block" {
		return tm, nil
	}
	t, err := chosenTopology(rc.Dir, o.d.Topology, c)
	if err == nil {
		tm.Rule, err = portBlockRule(t, c, tm.ID)
	}
	return tm, err
}

// A G2 run keeps its topology for the analysis: in topologyFile with the
// relay Kamailio chose, once that is known, and in ownTopologyFile as the
// run had it.
const (
	topologyFile    = "topology.json"
	ownTopologyFile = "run-topology.json"
)

// chosenTopology is pickedTopology, which it writes to dir's topologyFile.
func chosenTopology(dir string, t topology.Topology, calls ...g0a.Call) (topology.Topology, error) {
	t, err := pickedTopology(dir, t, calls...)
	if err != nil {
		return t, err
	}
	return t, lab.WriteRecord(filepath.Join(dir, topologyFile), t)
}

// pickedTopology is t with the caller of each of calls in the set of the
// relay that Kamailio sent the call's offer to, as the bridge capture in
// dir shows. A caller behind the lab's NAT is looked for at its address
// inside, and stays outside in t.
func pickedTopology(dir string, t topology.Topology, calls ...g0a.Call) (topology.Topology, error) {
	seen, err := g0a.ReadNATCall(dir, t, calls[0].Caller)
	if err != nil {
		return t, err
	}
	t.Sets = maps.Clone(t.Sets)
	for _, c := range calls {
		r, _, err := g0a.ChosenRelay(seen.UDPs, seen.Topology, c)
		if err != nil {
			return t, err
		}
		t.Sets[c.Caller] = r.SetID
	}
	return t, nil
}

// g2ControlTerm is the chart's default ControlTerm, g2Cfg where the
// chart's Kamailio Pod has g2.cfg, and g2Sets where a run keeps the
// SetAuthorities.
const (
	g2ControlTerm = "kamailio-0"
	g2Cfg         = "/cfg/g2.cfg"
	g2Sets        = "kamailio/g2-sets.json"
)

// The waits of a run's workload.
const (
	relayWait    = 60 * time.Second
	kamailioWait = 120 * time.Second
	uaWait       = 20 * time.Second
)

func (o labOps) cp() (lab.VM, error) { return o.d.Lab.HostOf("kamailio") }

func (o labOps) kubectl(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	cp, err := o.cp()
	if err != nil {
		return nil, err
	}
	out, _, err := onVM(ctx, o.d.Exec, o.d.SSH, cp.Mgmt, stdin, slices.Concat(kubectl, args)...)
	return out, err
}

func (o labOps) push(ctx context.Context, rc RunContext, c g0a.Call) error {
	if o.d.G2 {
		_, err := pushUAs(ctx, o.d.Exec, o.d.SSH, o.d.Lab, rc.Dir, rc.RunID, rc.Item.uas(c))
		return err
	}
	_, err := PushRunDir(ctx, o.d.Exec, o.d.SSH, o.d.Lab, rc.Dir, rc.RunID, rc.Item.calls(c)...)
	return err
}

func (o labOps) startNetem(ctx context.Context, rc RunContext, taps []netemTap) (netemSet, []string, error) {
	n, why, err := startNetem(ctx, o.d, rc.Dir, taps, rc.Item.netem())
	switch {
	case n != nil && err == nil && len(why) == 0:
		why, err = n.calibrate(ctx, rc.RunID)
	case n != nil && err != nil:
		// A netem that failed before its calibration keeps its records too.
		err = errors.Join(err, n.writeCalibration(netemCalibration{}, nil, err))
	}
	if n == nil {
		return nil, why, err
	}
	return n, why, err
}

func (o labOps) startCaptures(ctx context.Context, rc RunContext) (captureSet, error) {
	cs, err := StartCaptures(ctx, HostTcpdump(o.d.StateDir), o.d.host, o.d.Lab, rc.Dir)
	if cs == nil {
		return nil, err
	}
	// On the G2 path the gate's NG to each relay's backend passes lo.
	if o.d.G2 {
		if err := cs.startRelays(ctx, o.d, o.d.Topology.Relays, rc.Item.relayMedia()); err != nil {
			return nil, err
		}
	}
	if rc.Item.behindNAT() {
		if err := cs.startNAT(ctx, o.d); err != nil {
			return nil, err
		}
	}
	return cs, err
}

// startWorkload starts the relays as bare Pods, waits for each to log
// Startup complete and checks its priority, then Kamailio as a static Pod
// of this run, ready when the container of its new UID logs G0-READY:
// relays first, as Kamailio disables one it cannot reach. On the G2 path
// it only checks that the chart's Kamailio admits calls. Then it reads
// Kamailio's config.
func (o labOps) startWorkload(ctx context.Context, rc RunContext, c g0a.Call) error {
	if o.d.G2 {
		out, err := o.kubectl(ctx, nil, "get", "controlterm", g2ControlTerm, "-o", "jsonpath={.status.admission}")
		if err == nil && string(out) != "Open" {
			err = fmt.Errorf("ControlTerm %s has admission %q, want Open", g2ControlTerm, out)
		}
		if err == nil {
			_, err = o.readKamailioCfg(ctx, rc, "start")
		}
		if err == nil && rc.g2CfgChanges() {
			err = o.checkKamailioCfg(ctx, rc, g0a.KamailioStartCheckLog)
		}
		return err
	}
	su, err := setupOf(rc.Item, o.d.Topology, c)
	if err != nil {
		return err
	}
	for _, r := range o.d.Topology.Relays {
		pod, err := RelayPod(o.d.Topology, o.d.Lab, r, rc.RunID, relayArgs(o.d.Topology, r, su))
		if err == nil {
			_, err = o.kubectl(ctx, pod, "apply", "-f", "-")
		}
		if err != nil {
			return fmt.Errorf("relay %s: %w", r.Name, err)
		}
	}
	for _, r := range o.d.Topology.Relays {
		if err := o.waitLog(ctx, r.Name, "Startup complete"); err != nil {
			return err
		}
		if err := checkRelayScheduling(ctx, o.d, rc.Dir, r.Name); err != nil {
			return err
		}
	}
	cp, err := o.cp()
	if err == nil {
		err = InstallKamailio(ctx, o.d.Exec, o.d.SSH, cp.Mgmt, rc.RunID)
	}
	if err == nil {
		_, err = WaitKamailio(ctx, o.d.Exec, o.d.SSH, cp.Mgmt, rc.RunID, "", kamailioWait)
	}
	if err == nil {
		_, err = o.readKamailioCfg(ctx, rc, "start")
	}
	return err
}

// kamailioReadFile is where a run keeps the config files of the running
// Kamailio, one after the other, as read at at.
func kamailioReadFile(at runjson.CfgReadAt) string { return "kamailio/read-" + string(at) + ".cfg" }

// readKamailioCfg reads the config files of the running Kamailio and keeps
// them in kamailioReadFile(at).
func (o labOps) readKamailioCfg(ctx context.Context, rc RunContext, at runjson.CfgReadAt) ([]byte, error) {
	args := []string{"exec", "-n", "kube-system", "kamailio-cp", "-c", "kamailio", "--", "cat", "/cfg/g0.cfg", "/cfg/g0-sets.cfg", "/cfg/g0-variant.cfg"}
	if o.d.G2 {
		args = []string{"exec", "-n", "kamailio", "deploy/kamailio", "-c", "kamailio", "--", "cat", g2Cfg}
	}
	cfg, err := o.kubectl(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	name := filepath.Join(rc.Dir, kamailioReadFile(at))
	return cfg, errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, cfg, 0o600))
}

// waitLog waits until Pod name in the G0b namespace has logged want.
func (o labOps) waitLog(ctx context.Context, name, want string) error {
	deadline := o.d.Mono() + relayWait
	for {
		out, err := o.kubectl(ctx, nil, "logs", "-n", lab.Namespace, name)
		if err == nil && strings.Contains(string(out), want) {
			return nil
		}
		if o.d.Mono() >= deadline {
			return fmt.Errorf("%s has not logged %q within %v: %v", name, want, relayWait, err)
		}
		if err := o.d.Sleep(ctx, pollEvery); err != nil {
			return err
		}
	}
}

// wantImages are the images the build loaded, by reference: the pinned
// Kamailio by its repo digest too.
func (o labOps) wantImages() []WantImage {
	var w []WantImage
	for _, im := range o.d.Build.Images {
		wi := WantImage{Ref: im.Ref, ConfigDigest: im.ConfigDigest}
		if im.Ref == kamailiocfg.Image {
			// A pin without a digest stays whole and matches no repo digest.
			wi.RepoDigest = im.Ref
			if d, err := labctl.RepoDigest(im.Ref); err == nil {
				wi.RepoDigest = d
			}
		}
		w = append(w, wi)
	}
	return w
}

// imageDigest is the config digest of image ref in the build, empty when it
// loaded none.
func (o labOps) imageDigest(ref string) string {
	for _, w := range o.wantImages() {
		if w.Ref == ref {
			return w.ConfigDigest
		}
	}
	return ""
}

// checkImages compares each running container of the run's Pods, by the
// CRI's image_id on its node, and the pjsua image on each ua VM with what
// the build loaded, and checks that its wrapper reads the settings the
// callee of item rc.Item's call c needs. On the G2 path the Pods are the
// chart's, whose images but Kamailio's the stage loaded; the relays of M19
// and NG15 must run the build's RTPengine 26.3.
func (o labOps) checkImages(ctx context.Context, rc RunContext, c g0a.Call) []string {
	var got []RunningImage
	pods, bad := o.runPods(ctx)
	for _, p := range pods {
		cs, err := PodContainers(p.json)
		for _, c := range cs {
			if err != nil {
				break
			}
			var out []byte
			var cri RunningImage
			// JoinCRI names a container that has not started.
			if c.ContainerID != "" {
				if out, err = o.d.vm(ctx, p.vm, "sudo", "-n", "crictl", "inspect", "-o", "json", c.ContainerID); err == nil {
					cri, err = CRIContainer(out)
				}
			}
			if err == nil {
				c, err = JoinCRI(c, cri)
			}
			if err == nil && (o.d.G2 || c.ImageRef == kamailiocfg.Image) {
				if out, err = o.d.vm(ctx, p.vm, "sudo", "-n", "crictl", "inspecti", "-o", "json", c.ImageID); err == nil {
					c.RepoDigests, err = CRIImageRepoDigests(out, c.ImageID)
				}
			}
			got = append(got, c)
		}
		if err != nil {
			bad = append(bad, fmt.Sprintf("%s: %v", p.key, err))
		}
	}
	if o.d.G2 {
		chart := slices.DeleteFunc(slices.Clone(got), func(r RunningImage) bool { return r.ImageRef == kamailiocfg.Image })
		got = slices.DeleteFunc(got, func(r RunningImage) bool { return r.ImageRef != kamailiocfg.Image })
		bad = append(bad, CheckStageImages(chart, o.d.G2Images)...)
		// g3.sh may have given the relays of other runs another RTPengine.
		if ref := rc.Item.rtpengine(); ref != g0a.RTPengineImage {
			bad = append(bad, o.checkRTPengine(chart, ref)...)
		}
		// The chart's Pods are of the install, not of the run.
		bad = append(bad, CheckRunningImages(got, o.wantImages(), "")...)
	} else {
		bad = append(bad, CheckRunningImages(got, o.wantImages(), rc.RunID)...)
	}
	_, ref := rc.Item.pjsua()
	want := o.imageDigest(ref)
	for _, vm := range []string{"ua-1", "ua-2"} {
		v, _ := o.d.Lab.VM(vm)
		if err := CheckUAImage(ctx, RemoteRuntime(o.d.Exec, o.d.SSH, v.Mgmt), ref, want); err != nil {
			bad = append(bad, fmt.Sprintf("%s: %v", vm, err))
		}
	}
	su, _ := setupOf(rc.Item, o.d.Topology, c) // checked by runM01
	if err := wrapperReads(o.d, su.wrapperEnv()); err != nil {
		bad = append(bad, err.Error())
	}
	return bad
}

// checkRTPengine returns a problem for each relay of got that does not run
// the build's image ref. One that has not started is a problem already.
func (o labOps) checkRTPengine(got []RunningImage, ref string) []string {
	var bad []string
	for _, r := range got {
		if r.Container != "relay" || r.ImageID == "" {
			continue
		}
		if err := sameConfig(r.Pod+"/relay", r.ImageID, o.imageDigest(ref)); err != nil {
			bad = append(bad, fmt.Sprintf("%v of %s", err, ref))
		}
	}
	return bad
}

// runPod is a Pod of the run's workload, ns/name, its kubectl JSON and
// the VM it runs on.
type runPod struct {
	key, vm string
	json    []byte
}

// runPods are the Pods whose images a run checks: G0b's Kamailio and
// relays, or on the G2 path the chart's Kamailio Pod and the Pods of the
// topology's relays by Pod UID, whatever their names, which must each
// have one; and a problem for each it could not find.
func (o labOps) runPods(ctx context.Context) ([]runPod, []string) {
	var pods []runPod
	var bad []string
	if !o.d.G2 {
		keys := map[string]string{"kube-system/kamailio-cp": "kamailio"}
		for _, r := range o.d.Topology.Relays {
			keys[lab.Namespace+"/"+r.Name] = r.Name
		}
		for _, key := range slices.Sorted(maps.Keys(keys)) {
			ns, name, _ := strings.Cut(key, "/")
			vm, err := o.d.Lab.HostOf(keys[key])
			var out []byte
			if err == nil {
				out, err = o.kubectl(ctx, nil, "get", "pod", name, "-n", ns, "-o", "json")
			}
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s: %v", key, err))
				continue
			}
			pods = append(pods, runPod{key, vm.Name, out})
		}
		return pods, bad
	}
	out, err := o.kubectl(ctx, nil, "get", "pods", "-A", "-o", "json")
	var list struct{ Items []json.RawMessage }
	if err == nil {
		err = json.Unmarshal(out, &list)
	}
	if err != nil {
		return nil, []string{fmt.Sprintf("the chart's Pods: %v", err)}
	}
	relays := map[string]bool{}
	for _, item := range list.Items {
		var p struct {
			Metadata struct {
				Name, Namespace, UID string
				Labels               map[string]string
			}
			Spec struct{ NodeName string }
		}
		if err := json.Unmarshal(item, &p); err != nil {
			return nil, []string{fmt.Sprintf("the chart's Pods: %v", err)}
		}
		m := p.Metadata
		i := slices.IndexFunc(o.d.Topology.Relays, func(r topology.Relay) bool { return r.PodUID == m.UID })
		if i >= 0 {
			relays[o.d.Topology.Relays[i].Name] = true
		} else if m.Namespace != "kamailio" || m.Labels["app.kubernetes.io/name"] != "kamailio" {
			continue
		}
		vm, err := o.d.Lab.NodeVM(p.Spec.NodeName)
		if err != nil {
			bad = append(bad, fmt.Sprintf("%s/%s: %v", m.Namespace, m.Name, err))
			continue
		}
		pods = append(pods, runPod{m.Namespace + "/" + m.Name, vm.Name, item})
	}
	for _, r := range o.d.Topology.Relays {
		if !relays[r.Name] {
			bad = append(bad, "no Pod of relay "+r.Name)
		}
	}
	return pods, bad
}

// call starts the UAs of the run's calls, the callees first, each in
// podman on its VM, or c's as placeFirst does with redo, does the item's
// timed steps after c's connect, or after the second call's when
// startApart placed it, waits for the 200 to each caller's BYE in the
// bridge capture, and quits the UAs, or waits for a callee its wrapper
// kills, until each exits; it returns the end of c. Before the UAs it
// starts what the steps need: pidwatch on relay-1, nftclock on the lab
// host, a tool on a VM, and the first mark. What injected is ended, and
// the lab table restored, after the call, whatever stopped it.
func (o labOps) call(ctx context.Context, rc RunContext, c g0a.Call, ended <-chan struct{}, redo again) (end time.Time, err error) {
	t := o.d.Topology
	uas, err := uaRuns(t, rc, c)
	if err != nil {
		return time.Time{}, err
	}
	su, _ := setupOf(rc.Item, t, c) // checked by uaRuns
	var h *hostNFT
	var w *relayWatch
	var sent []runjson.Injection // by a tool on a VM
	defer func() {
		sctx, cancel := stopContext(ctx)
		defer cancel()
		err = errors.Join(err, endInjections(sctx, rc, h, w, sent))
	}()
	// Long enough for a stop 2 s before the end of a call that connects
	// late. On the G2 path the relay is known only once Kamailio sent the
	// offer, so the watch starts at the stop.
	watchFor := c.Duration + 30*time.Second
	if su.watch && !o.d.G2 {
		relay := o.d.Topology.Relays[0].Name
		if w, err = watchRelay(ctx, o.d, rc, relay, relay, lab.Namespace, watchFor); err != nil {
			return time.Time{}, err
		}
	}
	if su.hold != "" || slices.ContainsFunc(su.timed, func(t g0a.Timed) bool { return t.Rule != "" }) {
		if h, err = startHostNFT(ctx, o.d, rc.Dir); err != nil {
			return time.Time{}, err
		}
	}
	if su.hold != "" {
		if err := h.hold(su.hold); err != nil {
			return time.Time{}, err
		}
	}
	tools := path.Join(RunsDir, rc.RunID+"-tools")
	var relays []topology.Relay
	switch {
	case su.tool == "ngquery" && o.d.G2:
		// Kamailio picks the relay during the call: any relay's VM may
		// run the query.
		relays = t.Relays
	case su.tool == "ngquery":
		for _, b := range rc.Item.calls(c) {
			relay, err := t.Relay(t.Sets[b.Caller])
			if err != nil {
				return time.Time{}, err
			}
			relays = append(relays, relay)
		}
	}
	vms, err := relayVMs(o.d.Lab, topology.Topology{Relays: relays})
	if err != nil {
		return time.Time{}, err
	}
	for _, name := range vms {
		vm, _ := o.d.Lab.VM(name)
		defer func() {
			sctx, cancel := stopContext(ctx)
			defer cancel()
			_, rerr := o.d.vm(sctx, vm.Name, "rm", "-rf", "--", tools)
			err = errors.Join(err, rerr)
		}()
		if err := pushTool(ctx, o.d, rc.Dir, vm, su.tool, tools); err != nil {
			return time.Time{}, err
		}
	}
	if su.marks {
		if err := o.mark(ctx, rc, "before"); err != nil {
			return time.Time{}, err
		}
	}
	_, ref := rc.Item.pjsua()
	want := o.imageDigest(ref)
	start := func(ua uaRun) error {
		vm, err := o.d.Lab.HostOf(ua.name)
		if err != nil {
			return err
		}
		if err := o.d.Sleep(ctx, ua.after); err != nil {
			return err
		}
		return startUA(ctx, RemoteRuntime(o.d.Exec, o.d.SSH, vm.Mgmt), rc.Dir, ua, want)
	}
	pcap := filepath.Join(rc.Dir, "capture", "bridge.pcap")
	counted := c // the timed steps count from its connect
	if o.d.G2 && (rc.Item.pinned() || rc.Item.apart()) {
		if ended, err = o.placeByPick(ctx, rc, c, uas, start, redo, ended); err != nil {
			return time.Time{}, err
		}
		if rc.Item.apart() {
			counted = rc.Item.calls(c)[1]
		}
	} else {
		for _, ua := range uas {
			if err := start(ua); err != nil {
				return time.Time{}, err
			}
		}
	}
	callee, _ := t.UA(counted.Callee)
	connect := func(ctx context.Context) (time.Time, error) {
		return g0a.WaitConnect(ctx, pcap, netip.AddrPortFrom(callee.IP, t.SIPPort), ended, 30*time.Second)
	}
	var ierr error
	if len(su.calleeEnv) > 0 {
		ierr = o.giveConnect(ctx, rc, c.Callee, connect)
	}
	// Without the connect the steps have nothing to count from.
	if len(su.timed) > 0 && ierr == nil {
		ierr = atTimes(ctx, o.d, connect, su.timed, func(tm g0a.Timed) error {
			switch {
			case tm.Kind == "stop-relay" && o.d.G2:
				var err error
				if w, err = watchPick(ctx, o.d, rc, c, watchFor); err != nil {
					return err
				}
				return w.stop(ctx)
			case tm.Kind == "stop-relay":
				return w.stop(ctx)
			case tm.Kind == "foreign-rtp":
				// It ends 2 s before the caller hangs up.
				inv, err := g0a.CallerInvite(ctx, pcap, t, c, ended)
				in, err := sendForeign(ctx, o.d, rc, inv, err, c.Duration-g0a.QueryAfter-2*time.Second)
				sent = append(sent, in)
				return err
			case g0a.F05Kinds[tm.ID] != "":
				args, err := g0a.SRTPInjectArgs(ctx, pcap, pcap, t, c, tm.ID, ended)
				in, err := inject(ctx, o.d, rc, tm.ID, tm.Kind, args, err)
				sent = append(sent, in)
				return err
			case tm.ID == reofferID:
				vm, err := o.d.Lab.HostOf(c.Caller)
				if err != nil {
					return err
				}
				return g0a.OfferPCMA(ctx, RemoteRuntime(o.d.Exec, o.d.SSH, vm.Mgmt), t.Network+"-"+c.Caller)
			case tm.ID == queryID:
				for _, b := range rc.Item.calls(c) {
					inv, err := g0a.CallerInvite(ctx, pcap, t, b, ended)
					if err != nil {
						return fmt.Errorf("no Call-ID for the query of %s's call: %w", b.Caller, err)
					}
					if err := queryRelay(ctx, o.d, rc, tools, b, inv.CallID); err != nil {
						return err
					}
				}
				return nil
			}
			tm, err := o.blockOnPick(rc, c, tm)
			if err != nil {
				return err
			}
			return h.load(tm)
		})
	}
	end, err = o.waitEnd(ctx, pcap, su.nat, c, ended)
	errs := []error{ierr}
	for _, b := range rc.Item.calls(c)[1:] {
		_, werr := o.waitEnd(ctx, pcap, nil, b, ended)
		errs = append(errs, werr)
	}
	for _, ua := range slices.Backward(uas) {
		vm, _ := o.d.Lab.HostOf(ua.name)
		rt := RemoteRuntime(o.d.Exec, o.d.SSH, vm.Mgmt)
		if ua.exit == 0 {
			// A pjsua its wrapper killed has no threads left to read.
			errs = append(errs, checkUAScheduling(ctx, rc.Dir, rt, ua.name, ua.spec.Name, "end"))
		}
		code, qerr := ua.stop(ctx, rt, ua.spec.Name)
		if qerr == nil && code != ua.exit {
			qerr = fmt.Errorf("%s exited %d, want %d", ua.name, code, ua.exit)
		}
		errs = append(errs, qerr)
	}
	if su.marks {
		errs = append(errs, o.mark(ctx, rc, side("after")))
	}
	return end, errors.Join(append([]error{err}, errs...)...)
}

// waitEnd waits for the end of call c, whose caller is behind n if it is
// not nil: Kamailio then answers it at the port n gave it, and the callee
// hangs up.
func (o labOps) waitEnd(ctx context.Context, pcap string, n *nat.NAT, c g0a.Call, ended <-chan struct{}) (time.Time, error) {
	t := o.d.Topology
	caller, _ := t.UA(c.Caller)
	at := netip.AddrPortFrom(caller.IP, t.SIPPort)
	if n != nil {
		kamailio := netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)
		var err error
		if at, err = g0a.WaitMapped(ctx, pcap, *n, ended, func(u capture.UDP) bool { return u.Dst == kamailio }); err != nil {
			return time.Time{}, err
		}
		return g0a.WaitCalleeBye(ctx, pcap, at, ended, c.Duration+30*time.Second)
	}
	return g0a.WaitCallEnd(ctx, pcap, at, ended, c.Duration+30*time.Second)
}

// giveConnect waits for the connect and writes its time to the connect
// file of callee, on its VM for its wrapper and in rc.Dir for
// g0a.CheckConnect.
func (o labOps) giveConnect(ctx context.Context, rc RunContext, callee string, connect func(context.Context) (time.Time, error)) error {
	at, err := connect(ctx)
	if err != nil {
		return err
	}
	vm, err := o.d.Lab.HostOf(callee)
	if err != nil {
		return err
	}
	line := g0a.ConnectTime(at)
	file := path.Join(callee, "in", path.Base(g0a.ConnectFile))
	if err := os.WriteFile(filepath.Join(rc.Dir, file), []byte(line), 0o644); err != nil {
		return err
	}
	// Readable by the wrapper's user, and whole when it reads it.
	_, err = o.d.vm(ctx, vm.Name, "sh", "-c", `umask 022 && printf %s "$1" >"$2.tmp" && mv -- "$2.tmp" "$2"`, "sh", line, path.Join(RunsDir, rc.RunID, file))
	if err != nil {
		return fmt.Errorf("give %s the connect: %w", callee, err)
	}
	return nil
}

// side is the side of a mark.
type side = runjson.MarkerSide

// markersFile keeps a run's marks.
const markersFile = "capture/markers.json"

// mark sends the marks for side from the injection point and adds them to
// the run's markers: one to relay-1's discard port and one to each UA's.
// The injection point has no capture point of its own, so each UA VM's
// tap sees only the marks sent to its UAs.
func (o labOps) mark(ctx context.Context, rc RunContext, s side) error {
	t := o.d.Topology
	ms, err := readMarkers(rc.Dir)
	if err != nil {
		return err
	}
	dsts := []netip.Addr{t.Relays[0].IP}
	for _, ua := range t.UAs {
		dsts = append(dsts, ua.IP)
	}
	for i, to := range dsts {
		out, err := o.d.injector(ctx, "mark", "-from", t.Injector.IP.String(),
			"-to", netip.AddrPortFrom(to, g0a.DiscardPort).String(), "-run", rc.RunID, "-when", string(s))
		var m runjson.Marker
		if err == nil {
			m, err = g0a.ParseMark(out, s)
		}
		if err != nil {
			return fmt.Errorf("mark %s to %s: %w", s, to, err)
		}
		if i > 0 {
			m.ID = g0a.UAMarkID(s, t.UAs[i-1].Name)
		}
		ms = append(ms, m)
	}
	if err := os.MkdirAll(filepath.Join(rc.Dir, "capture"), 0o755); err != nil {
		return err
	}
	return lab.WriteRecord(filepath.Join(rc.Dir, markersFile), ms)
}

// readMarkers returns the marks of the run in dir, none if it made none.
func readMarkers(dir string) ([]runjson.Marker, error) {
	var ms []runjson.Marker
	b, err := os.ReadFile(filepath.Join(dir, markersFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &ms)
	}
	return ms, err
}

// endInjections ends what injected in run rc, nftclock h and pidwatch w,
// either of them nil, and keeps their injections in one record, with
// those sent from a VM.
func endInjections(ctx context.Context, rc RunContext, h *hostNFT, w *relayWatch, sent []runjson.Injection) error {
	var ins []runjson.Injection
	var errs []error
	if h != nil {
		hi, err := h.stop(ctx)
		ins, errs = append(ins, hi...), append(errs, err)
	}
	if w != nil {
		in, err := w.end(ctx)
		if err == nil {
			ins = append(ins, in)
		}
		errs = append(errs, err)
	}
	if ins = append(ins, sent...); len(ins) > 0 {
		errs = append(errs, lab.WriteRecord(filepath.Join(rc.Dir, injectionsFile), ins))
	}
	return errors.Join(errs...)
}

// uaRun is a UA of a call: its container, how the call ends it and with
// what exit code, and how long after the UA before it it starts.
type uaRun struct {
	name  string
	spec  containers.Spec
	stop  func(context.Context, *containers.Runtime, string) (int, error)
	exit  int
	after time.Duration
}

// uaRuns returns the UAs of the calls of run rc with call c on t, in the
// order they start, the callees first: each quits on q, but a callee whose
// wrapper kills pjsua is waited for. The caller of a second call starts 0
// to 500 ms, as the item's seed picks, after the first's is ready.
func uaRuns(t topology.Topology, rc RunContext, c g0a.Call) ([]uaRun, error) {
	su, err := setupOf(rc.Item, t, c)
	if err != nil {
		return nil, err
	}
	args, err := callArgs(t, rc.Item, c, su)
	if err != nil {
		return nil, err
	}
	var callees, callers []uaRun
	for _, call := range rc.Item.calls(c) {
		ee, _ := t.UA(call.Callee)
		er, _ := t.UA(call.Caller)
		callees = append(callees, uaRun{name: call.Callee, spec: UASpec(t, ee, rc.RunID, args[call.Callee]), stop: StopUA})
		callers = append(callers, uaRun{name: call.Caller, spec: UASpec(t, er, rc.RunID, args[call.Caller]), stop: StopUA})
	}
	if f := rc.Item.fork(); f != nil {
		to, _ := t.UA(f.To)
		callees = append(callees, uaRun{name: f.To, spec: UASpec(t, to, rc.RunID, args[f.To]), stop: StopUA})
	}
	if len(callers) > 1 {
		callers[1].after = time.Duration(rc.Item.Seed%501) * time.Millisecond
	}
	if su.nat != nil {
		s := &callers[0].spec
		s.HostNetwork, s.Netns = false, lab.UANatNetns
	}
	uas := append(callees, callers...)
	for i := range uas {
		_, uas[i].spec.Image = rc.Item.pjsua()
	}
	uas[0].spec.Env = su.wrapperEnv()
	if su.killed {
		// SIGKILL, in place of q.
		uas[0].stop, uas[0].exit = g0a.WaitUAExit, 128+9
	}
	return uas, nil
}

// startUA starts ua with rt, checks that it runs image want, waits for
// pjsua's menu prompt and checks its priority for the run in dir.
func startUA(ctx context.Context, rt *containers.Runtime, dir string, ua uaRun, want string) error {
	s := ua.spec
	if err := rt.Start(ctx, s); err != nil {
		return fmt.Errorf("start %s: %w", s.Name, err)
	}
	if err := CheckUAContainer(ctx, rt, s.Name, want); err != nil {
		return err
	}
	if err := g0a.WaitUA(ctx, rt, s.Name, uaWait); err != nil {
		return err
	}
	return checkUAScheduling(ctx, dir, rt, ua.name, s.Name, "start")
}

func (o labOps) pull(ctx context.Context, rc RunContext, c g0a.Call) error {
	_, err := pullUAs(ctx, o.d.Exec, o.d.SSH, o.d.Lab, rc.Dir, rc.RunID, rc.Item.uas(c))
	return err
}

// teardown keeps Kamailio's log where Analyze reads it, deletes the relay
// Pods and waits for them to go, removes the manifest and the UA
// containers, and confirms none is left.
func (o labOps) teardown(ctx context.Context, rc RunContext) (cleanup, evidence error) {
	var errs []error
	// Without the log Analyze lacks evidence; nothing is left on the lab
	// for it, when Kamailio never started.
	log := []string{"logs", "-n", "kube-system", "kamailio-cp"}
	if o.d.G2 {
		log = []string{"logs", "-n", "kamailio", "deploy/kamailio", "-c", "kamailio"}
	}
	out, evidence := o.kubectl(ctx, nil, log...)
	if evidence == nil {
		evidence = os.WriteFile(filepath.Join(rc.Dir, "logs", "dravoip-g0b-kamailio.log"), out, 0o644)
	}
	_, err := o.kubectl(ctx, nil, "delete", "pods", "-n", lab.Namespace, "--all", "--wait=true", "--timeout=60s")
	errs = append(errs, err)
	if _, err = o.d.vm(ctx, "cp", "sudo", "-n", "rm", "-f", "--", KamailioManifest); err != nil {
		errs = append(errs, err)
	}
	for _, ua := range []string{"ua-1", "ua-2"} {
		v, _ := o.d.Lab.VM(ua)
		rt := RemoteRuntime(o.d.Exec, o.d.SSH, v.Mgmt)
		for _, u := range o.d.Topology.UAs {
			if vm, _ := o.d.Lab.HostOf(u.Name); vm.Name == ua {
				if err := rt.Remove(ctx, o.d.Topology.Network+"-"+u.Name); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	// After the containers, which hold the namespace.
	if rc.Item.behindNAT() {
		errs = append(errs, labctl.UANatDown(ctx, o.d.env()))
	}
	for _, left := range leftovers(ctx, o.d) {
		if !strings.Contains(left, "dravoip-mon-") {
			errs = append(errs, errors.New(left))
		}
	}
	return errors.Join(errs...), evidence
}
