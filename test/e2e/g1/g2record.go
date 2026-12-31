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

package g1

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	planner "github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// NoteG2 adds to r the record of the G2 path that lib.sh's g2_record
// left in dir/record/g2, with the g2.cfg that g3.sh read once Kamailio was up
// in dir/record/g2-start, and the images that the Kamailio Pod in pods, an
// API snapshot, ran; Kamailio's by the config ID in its record in images.
// The record holds only when it is there, Kamailio's g2.cfg was the stage's
// and accepted by kamailio -c at the start and at the end, and g2.cfg logs a
// G2-FORBIDDEN line, without which the 403 replies cannot be counted. It
// needs the SetAuthorities, the ControlTerm, voip-controller's witness
// source and the settings of g2.cfg at the start and at the end too, and no
// field of r's Kamailio, G2 and images that run.json's schema requires may
// be empty. When the record does not hold but a guard line or 403 reply is
// in Kamailio's log, r.G2 may have the counts alone.
func (r *VariantRun) NoteG2(dir string, pods []byte, images []lab.ImageRef) error {
	rec := filepath.Join(dir, "record", "g2")
	p, err := kamailioPod(pods)
	if err != nil {
		return err
	}
	var g runjson.G2
	g.GuardLines, g.Replies403 = guardLines(rec, p)
	// A count of 0 means nothing until g2.cfg is known to be the stage's.
	for _, n := range g.GuardLines {
		if n > 0 {
			r.G2 = &g
		}
	}
	if n := g.Replies403; n != nil && *n > 0 {
		r.G2 = &g
	}
	stage, err := os.ReadFile(filepath.Join(rec, "stage-g2.cfg.sha256"))
	if err != nil {
		return err
	}
	ua, err := os.ReadFile(filepath.Join(rec, "kamailio", "ua.list"))
	if err != nil {
		return err
	}
	// The chart's block scalar drops the final newlines, and g2cfg_sha256
	// hashes the stage's file without them. A run that starts with an older
	// chart has that one's hash beside its first read.
	sum := strings.TrimSpace(string(stage))
	first := sum
	if b, err := os.ReadFile(filepath.Join(rec+"-start", "stage-g2.cfg.sha256")); err == nil {
		first = strings.TrimSpace(string(b))
	}
	var reads []runjson.CfgRead
	for _, read := range []struct {
		at       runjson.CfgReadAt
		dir, sum string
	}{{"start", rec + "-start", first}, {"end", rec, sum}} {
		cfg, err := os.ReadFile(filepath.Join(read.dir, g0a.G2Cfg))
		if err != nil {
			return err
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(bytes.TrimRight(cfg, "\n"))); got != read.sum {
			return fmt.Errorf("the Kamailio Pod's g2.cfg has SHA-256 %s at the %s, the stage's %s", got, read.at, read.sum)
		}
		if !bytes.Contains(cfg, []byte("G2-FORBIDDEN")) {
			return errors.New("the Kamailio Pod's g2.cfg logs no G2-FORBIDDEN line")
		}
		c, err := g0a.StageConfigReads(read.dir, g0a.G2Cfg, read.at)
		if err != nil {
			return fmt.Errorf("the Kamailio Pod's g2.cfg at the %s: %w", read.at, err)
		}
		reads = append(reads, c...)
	}
	params, err := g0a.Modparams(filepath.Join(rec, g0a.G2Cfg))
	if err != nil {
		return err
	}
	kamailio, err := kamailioImage(p, images)
	if err != nil {
		return err
	}
	ref, executor := podImage(p, "executor")
	if executor == "" {
		return fmt.Errorf("pod %s has no image ID of container executor", p.Name)
	}
	// kind gives an image ID without a repo.
	if _, digest, ok := strings.Cut(executor, "@"); ok {
		executor = digest
	}
	r.Kamailio = &runjson.Kamailio{Image: kamailio, CfgSHA256: runjson.SHA256(sum), Modparams: params, CfgReads: reads}
	g.ExecutorImage = runjson.PodImage{Ref: ref, Digest: runjson.ImageID(executor)}
	g.UAListSHA256 = runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(ua)))
	r.G2 = &g
	src, err := witnessSource(pods)
	r.G2.WitnessSource = src
	errs := []error{err}
	for _, o := range []struct {
		id         runjson.ID
		file, kind string
		to         *runjson.ID
	}{{"g2-setauthorities", "setauthorities.json", "SetAuthority", &r.G2.SetAuthority},
		{"g2-controlterms", "controlterms.json", "ControlTerm", &r.G2.ControlTerm}} {
		b, err := os.ReadFile(filepath.Join(rec, o.file))
		if err == nil {
			err = HasKind(b, o.kind)
		}
		if err == nil {
			err = r.Save(dir, o.id, "api-snapshot", "record/g2/"+o.file, b)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", o.file, err))
			continue
		}
		*o.to = o.id
		if o.kind == "SetAuthority" {
			r.Kamailio.SetsSHA256 = runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(b)))
		}
	}
	errs = append(errs, runjson.CheckFields("kamailio", r.Kamailio), runjson.CheckFields("g2", r.G2),
		runjson.CheckFields("build.images", r.Build.Images))
	return errors.Join(append(errs, r.noteCfgReads(dir), r.noteClocks(dir), r.noteEvents(dir), r.noteRelayLogs(dir, pods))...)
}

// noteRawG2 is NoteG2 for a record that the lab host left in dir's raw. r
// lists its files from dir.
func (r *VariantRun) noteRawG2(dir string, pods []byte, images []lab.ImageRef) error {
	n := len(r.Files)
	err := r.NoteG2(filepath.Join(dir, "raw"), pods, images)
	for i := range r.Files[n:] {
		r.Files[n+i].Path = "raw/" + r.Files[n+i].Path
	}
	return err
}

// noteCfgReads lists in r the value of each setting of Kamailio's g2.cfg
// at the start and at the end, by what g2_config kept of both.
func (r *VariantRun) noteCfgReads(dir string) error {
	reads, unread := g0a.G2CfgReads(dir)
	b, err := json.MarshalIndent(reads, "", "  ")
	if err == nil {
		err = r.Save(dir, "g2-cfg-reads", "harness-log", "record/g2/cfg-reads.json", append(b, '\n'))
	}
	return errors.Join(unread, err)
}

// noteEvents lists in r the Events of Kamailio's namespace. The executor
// records one when it first admits calls, so none of its own is an error.
func (r *VariantRun) noteEvents(dir string) error {
	const file = "record/g2/events.json"
	b, err := os.ReadFile(filepath.Join(dir, file))
	var l corev1.EventList
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	if err != nil {
		return fmt.Errorf("events.json: %w", err)
	}
	if !slices.ContainsFunc(l.Items, func(e corev1.Event) bool { return e.Source.Component == "voip-kamailio-executor" }) {
		return errors.New("events.json has no Event of the executor")
	}
	return r.Save(dir, "g2-events", "api-snapshot", file, b)
}

// noteRelayLogs lists in r the log of each relay in the API snapshot pods
// whose container ran on a VM that answered; one that is missing is an
// error.
func (r *VariantRun) noteRelayLogs(dir string, pods []byte) error {
	var l struct{ Items []corev1.Pod }
	if err := json.Unmarshal(pods, &l); err != nil {
		return err
	}
	var errs []error
	for _, p := range l.Items {
		if vmSkipped(dir, p.Spec.NodeName) || !slices.ContainsFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool {
			return s.Name == "relay" && s.ContainerID != ""
		}) {
			continue
		}
		name := "relay-" + p.Namespace + "-" + p.Name
		file := "record/g2/logs/" + name + ".log"
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err == nil {
			err = r.Save(dir, runjson.ID(name+"-log"), "container-log", file, b)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// vmSkipped says whether g3.sh's record skipped vm, which did not answer.
func vmSkipped(dir, vm string) bool {
	skipped, _ := os.ReadFile(filepath.Join(dir, "record", "skipped.txt"))
	return strings.Contains("\n"+string(skipped), "\n"+vm+" ")
}

// noteClocks lists in r the clock probes of the lab's VMs that g2_record
// left in dir. It returns an error that names each VM without one, but
// for those in skipped.txt, whose VMs did not answer.
func (r *VariantRun) noteClocks(dir string) error {
	var errs []error
	for _, vm := range lab.G0b().VMs {
		if vmSkipped(dir, vm.Name) {
			continue
		}
		file := "record/g2/clock/probe-" + vm.Name + ".txt"
		b, err := os.ReadFile(filepath.Join(dir, file))
		var p clock.Record
		if err == nil {
			p, err = clock.ParseProbes(bytes.NewReader(b))
		}
		if err == nil && (len(p.Probes) == 0 || p.Final == nil) {
			err = errors.New("no probe or no final line")
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("the clock probe of %s: %w", vm.Name, err))
			continue
		}
		errs = append(errs, r.Save(dir, runjson.ID("clock-"+vm.Name), "clock-probes", file, b))
	}
	return errors.Join(errs...)
}

// HasKind returns an error unless list, a kubectl get -o json, has an
// object and all are of kind.
func HasKind(list []byte, kind string) error {
	var l struct{ Items []metav1.TypeMeta }
	if err := json.Unmarshal(list, &l); err != nil {
		return err
	}
	if len(l.Items) == 0 || slices.ContainsFunc(l.Items, func(m metav1.TypeMeta) bool { return m.Kind != kind }) {
		return fmt.Errorf("want one or more objects, all of kind %s", kind)
	}
	return nil
}

// witnessSource returns the --witness-source that the voip-controller
// Pods in snapshot run with.
func witnessSource(snapshot []byte) (runjson.WitnessSource, error) {
	var list struct{ Items []corev1.Pod }
	if err := json.Unmarshal(snapshot, &list); err != nil {
		return "", err
	}
	var got []string
	for _, p := range list.Items {
		if p.Labels["app.kubernetes.io/name"] == "voip-controller" {
			v, _ := planner.WitnessSource(p)
			got = append(got, v)
		}
	}
	if len(got) == 0 || slices.ContainsFunc(got, func(v string) bool { return v != "kamailio" }) {
		return "", fmt.Errorf("the voip-controller Pods have --witness-source %q, want kamailio", got)
	}
	return "kamailio", nil
}

// guardLines counts g2.cfg's guard lines and 403 replies in the logs of
// p's kamailio container in rec: its current one and, after a restart, the
// one before. Both are absent when kamailio-restarts.txt does not show that
// the logs are p's, or when CountGuards refuses them. The logs of the Pods
// that a driver replaced count too. When the logs are not of all p's
// containers, or may be of the same one, or when the install's file and
// replacedPods do not lead from the Pod of the install to p, the counts are
// those of the first log with a line to count, and absent without one.
func guardLines(rec string, p corev1.Pod) (map[string]int64, *int64) {
	// kamailio_restarts before the logs and after. A missing file reads as
	// empty.
	b, _ := os.ReadFile(filepath.Join(rec, "logs", "kamailio-restarts.txt"))
	before, after, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	f, g := strings.Fields(before), strings.Fields(after)
	start, _ := os.ReadFile(filepath.Join(rec+"-start", "logs", "kamailio-restarts.txt"))
	installed, _, _ := strings.Cut(string(start), " ")
	logs, whole := replacedPods(filepath.Dir(filepath.Dir(rec)), installed, string(p.UID))
	if len(f) != 4 || f[0] != string(p.UID) || len(g) == 0 || g[0] != f[0] {
		return firstCounted(logs)
	}
	restarts, err := strconv.Atoi(f[1])
	names := []string{"kamailio.log"}
	if restarts > 0 {
		names = append(names, "kamailio-previous.log")
	}
	for _, name := range names {
		b, _ := os.ReadFile(filepath.Join(rec, "logs", name)) // a missing log is not whole either
		logs = append(logs, b)
	}
	// p is from before the first read, so its count is not greater.
	if err == nil && before == after && f[2] != f[3] && restarts <= 1 && whole &&
		!slices.ContainsFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool {
			return s.Name == "kamailio" && int(s.RestartCount) > restarts
		}) {
		if lines, forbidden, err := CountGuards(logs...); err == nil {
			return lines, &forbidden
		}
		return nil, nil
	}
	return firstCounted(logs)
}

// firstCounted counts the first of logs that has a line to count.
func firstCounted(logs [][]byte) (map[string]int64, *int64) {
	for _, log := range logs {
		// With nil, a log not read whole, only a log with a line to count passes.
		if lines, forbidden, err := CountGuards(log, nil); err == nil {
			return lines, &forbidden
		}
	}
	return nil, nil
}

// replacedPods returns the logs of the Kamailio Pods that a driver replaced,
// and whether they lead from the installed Pod to uid without a gap. Each
// line of dir's kamailio-pods.txt has a Pod's UID, that of the next one, and
// "whole" when its log was read to the Pod's end and it never restarted. A
// driver that stopped early can leave a log that no line names.
func replacedPods(dir, installed, uid string) (logs [][]byte, whole bool) {
	b, _ := os.ReadFile(filepath.Join(dir, "kamailio-pods.txt"))
	next, whole := installed, installed != ""
	named := []string{uid} // uid's own log is among the record's
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) != 3 {
			whole = false
			break
		}
		named = append(named, f[0])
		log, _ := os.ReadFile(filepath.Join(dir, "kamailio-pods", filepath.Base(f[0])+".log"))
		logs = append(logs, log)
		whole = whole && f[0] == next && f[2] == "whole"
		next = f[1]
	}
	files, _ := filepath.Glob(filepath.Join(dir, "kamailio-pods", "*.log")) // the pattern is well formed
	for _, file := range files {
		if slices.Contains(named, strings.TrimSuffix(filepath.Base(file), ".log")) {
			continue
		}
		log, _ := os.ReadFile(file)
		logs, whole = append(logs, log), false
	}
	return logs, whole && next == uid
}

// CountGuards counts g2.cfg's guard lines and 403 replies in Kamailio's
// logs, one of each container. A log that has no G2-READY line or that was
// not read whole is an error, unless the logs have a line to count.
func CountGuards(logs ...[]byte) (map[string]int64, int64, error) {
	lines, forbidden, found := map[string]int64{}, int64(0), false
	var errs []error
	for _, log := range logs {
		l, n, err := runjson.GuardLines(string(log))
		if err == nil {
			err = LogCut(log)
		}
		errs = append(errs, err)
		for k, v := range l {
			lines[k] += v
			found = found || v > 0
		}
		forbidden += n
	}
	if err := errors.Join(errs...); err != nil && !found && forbidden == 0 {
		return nil, 0, err
	}
	return lines, forbidden, nil
}

// Guards returns an error unless lines, the lines of each of g2.cfg's
// guards, and forbidden, its 403 replies, are none: a guard refuses only
// what a correct path does not send.
func Guards(lines map[string]int64, forbidden int64) error {
	var errs []error
	for _, k := range runjson.G2Guards {
		if lines[k] > 0 {
			errs = append(errs, fmt.Errorf("the log has %d %s lines", lines[k], k))
		}
	}
	if forbidden > 0 {
		errs = append(errs, fmt.Errorf("the log has %d G2-FORBIDDEN lines", forbidden))
	}
	return errors.Join(errs...)
}

// KamailioGuards judges, as the observation of kind, the guard lines and
// 403 replies that g counts in Kamailio's log of a run: each is to be 0,
// and without a count, or a record g, the run is void.
func KamailioGuards(kind string, g *runjson.G2) Observation {
	if g == nil || g.GuardLines == nil || g.Replies403 == nil {
		return NewObservation(kind, nil, []string{"the guard lines and 403 replies in Kamailio's log were not counted"})
	}
	if err := Guards(g.GuardLines, *g.Replies403); err != nil {
		return NewObservation(kind, strings.Split(err.Error(), "\n"), nil)
	}
	return NewObservation(kind, nil, nil)
}

// kamailioPod returns the chart's one Kamailio Pod in snapshot, whose items
// may be of other kinds too. KubeVoIP's Kamailio has the same name label.
func kamailioPod(snapshot []byte) (corev1.Pod, error) {
	var list struct{ Items []corev1.Pod }
	if err := json.Unmarshal(snapshot, &list); err != nil {
		return corev1.Pod{}, err
	}
	pods := slices.DeleteFunc(list.Items, func(p corev1.Pod) bool {
		return p.Labels["app.kubernetes.io/name"] != "kamailio" || p.Labels["app.kubernetes.io/part-of"] != "dra-voip"
	})
	if len(pods) != 1 {
		return corev1.Pod{}, fmt.Errorf("the snapshot has %d Kamailio Pods, want 1", len(pods))
	}
	return pods[0], nil
}

// kamailioImage returns the config ID of the image that p's kamailio
// container ran, from the record in images of its spec image. kubelet
// gives a pulled image's repo digest as its image ID, and the config ID
// of one that kind loaded without a repo digest.
func kamailioImage(p corev1.Pod, images []lab.ImageRef) (runjson.ImageID, error) {
	ref, id := podImage(p, "kamailio")
	i := slices.IndexFunc(images, func(im lab.ImageRef) bool { return im.Ref == ref })
	if i < 0 || images[i].ConfigDigest == "" {
		return "", fmt.Errorf("the build has no record of Kamailio's image %s with a config digest", ref)
	}
	if im := images[i]; id != im.ConfigDigest && !slices.Contains(im.RepoDigests, id) {
		return "", fmt.Errorf("pod %s ran Kamailio's image %q, which the build's record of %s does not name", p.Name, id, ref)
	}
	return runjson.ImageID(images[i].ConfigDigest), nil
}

// podImage returns the image of container c in p's spec and the image ID
// in its status.
func podImage(p corev1.Pod, c string) (ref, id string) {
	if i := slices.IndexFunc(p.Spec.Containers, func(s corev1.Container) bool { return s.Name == c }); i >= 0 {
		ref = p.Spec.Containers[i].Image
	}
	if i := slices.IndexFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool { return s.Name == c }); i >= 0 {
		id = p.Status.ContainerStatuses[i].ImageID
	}
	return ref, id
}
