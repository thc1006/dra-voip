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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// handoverRun is a run of x03handover.sh whose call starts at 12:00:01:
// Restart has all Pods after it, logs are ua-a's and ua-b's, seconds is the
// length of their recordings, and silent the second that ua-b did not hear,
// if not 0.
type handoverRun struct {
	Restart
	lab             LabRestart
	both            []corev1.Pod
	oldLog          string
	logs            [2]string
	seconds, silent int
}

// sipLine is a message of the call that pjsua sent (TX) or got (RX) at hms.
func sipLine(hms, dir, start, cseq string) string {
	const sdp = "v=0\r\no=- 1 1 IN IP4 10.89.0.3\r\ns=-\r\nc=IN IP4 10.89.0.3\r\nt=0 0\r\nm=audio 1100 RTP/AVP 0\r\n"
	return fmt.Sprintf("%s.000 %22s  %s 400 bytes msg:\n%s\r\nCall-ID: c1\r\nCSeq: %s\r\nFrom: <sip:ua-a@10.89.0.221>;tag=f\r\n"+
		"To: <sip:ua-b@10.89.0.222>\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s\n--end msg--\n", hms, "pjsua_core.c", dir, start, cseq, len(sdp), sdp)
}

func goodHandover() handoverRun {
	const invite, bye = "INVITE sip:ua-b@10.89.0.222 SIP/2.0", "BYE sip:ua-b@10.89.0.222 SIP/2.0"
	at := func(s int) time.Time { return time.Date(2026, 12, 17, 12, 0, s, 0, time.UTC) }
	first, second := controllerPod("a", 0), controllerPod("b", 0)
	first.Status.Phase, second.Status.Phase = corev1.PodRunning, corev1.PodRunning
	r := handoverRun{lab: labRestart(), seconds: 120, both: []corev1.Pod{first, second}, oldLog: "voip-controller: lost the Lease dra-voip-system/voip-controller\n",
		logs: [2]string{
			sipLine("12:00:01", "TX", invite, "1 INVITE") + sipLine("12:00:01", "RX", "SIP/2.0 200 OK", "1 INVITE") + sipLine("12:02:01", "TX", bye, "2 BYE"),
			sipLine("12:00:01", "RX", invite, "1 INVITE") + sipLine("12:02:01", "RX", bye, "2 BYE")}}
	r.Restart = Restart{Before: cluster(first), After: cluster(second), Return: nodeSeen(), Log: "level=INFO msg=leading\n",
		Marks: map[string]time.Time{"side-by-side": at(6), "stop": at(10), "fenced": at(19), "resume": at(20)}}
	r.After.Controllers = append(r.After.Controllers, controllerPod("a", 1))
	r.After.Leases = lease("vc-b")
	for i := range r.lab.Sets {
		s := set(fmt.Sprintf("set-%d", i+1), 2, "2026-12-19T10:00:06Z")
		s.Spec.Term, s.Spec.Revision, s.Status.Revision, s.Status.ReadBack = 2, 5, 5, "Matched"
		r.lab.Sets[i] = s
	}
	return r
}

func (r handoverRun) write(t *testing.T) string {
	t.Helper()
	dir := writeX03(t, r.Restart)
	writeLabRestart(t, dir, r.lab)
	writeCluster(t, dir, "both", Cluster{Controllers: r.both})
	call := filepath.Join(dir, "handover", "call")
	var errs []error
	for i, ua := range []string{"ua-a", "ua-b"} {
		out := filepath.Join(call, ua, "out")
		s := tone.Sine(tone.Frequencies[topology.G0a().UAs[1-i].Tone], g0a.ToneAmplitude, 0, 8000, r.seconds*8000)
		if i == 1 && r.silent > 0 {
			clear(s[r.silent*8000 : (r.silent+1)*8000])
		}
		errs = append(errs, os.MkdirAll(out, 0o755), wav.Write(filepath.Join(out, "rec.wav"), 8000, s),
			os.WriteFile(filepath.Join(out, "pjsua.log"), []byte(r.logs[i]), 0o644))
	}
	errs = append(errs, os.WriteFile(filepath.Join(dir, "controller-old.log"), []byte(r.oldLog), 0o644))
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	return dir
}

// notHeld are the kinds of obs that do not hold, each with its result.
func notHeld(obs []g1.Observation) []string {
	var out []string
	for _, o := range obs {
		if o.Result != "holds" {
			out = append(out, fmt.Sprintf("%s %s", o.Kind, o.Result))
		}
	}
	slices.Sort(out)
	return out
}

func TestX03Handover(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		change  func(*handoverRun)
		want    []string // of notHeld
		verdict string
	}{
		{"a handover", func(*handoverRun) {}, nil, "PASS"},
		{"a relay Pod made again", func(r *handoverRun) { r.After.Relays[0].UID = "remade" }, []string{"x03-relays-kept fail"}, "FAIL"},
		{"a block taken for empty", func(r *handoverRun) { r.After.Epochs = nil }, []string{"x03-blocks-kept fail"}, "FAIL"},
		{"a second without the peer's tone", func(r *handoverRun) { r.silent = 15 }, []string{"m15-heard-throughout fail"}, "FAIL"},
		{"a BYE that no UA sent", func(r *handoverRun) {
			r.logs[0] = strings.Replace(r.logs[0], "TX 400 bytes msg:\nBYE", "RX 400 bytes msg:\nBYE", 1)
			r.logs[1] += "12:02:10.000           pjsua_core.c  done\n"
		}, []string{"x03-call-kept fail"}, "FAIL"},
		{"a short recording", func(r *handoverRun) { r.seconds = 110 }, []string{"m15-heard-throughout void"}, "INVALID"},
		{"an empty log of ua-b", func(r *handoverRun) { r.logs[1] = "" }, []string{"x03-call-kept void", "x03-precondition void"}, "INVALID"},
		{"the first leader runs on", func(r *handoverRun) { r.After.Controllers[1] = controllerPod("a", 0) }, []string{"x03-old-leader-ended fail"}, "FAIL"},
		{"kubelet ended the first leader", func(r *handoverRun) { r.oldLog = "level=INFO msg=leading\n" }, []string{"x03-old-leader-ended void"}, "INVALID"},
		{"the first leader's log is cut", func(r *handoverRun) { r.oldLog += "level=INFO" }, []string{"x03-old-leader-ended void"}, "INVALID"},
		{"the first leader keeps the Lease", func(r *handoverRun) { r.After.Leases = lease("vc-a") }, []string{"x03-controller-works fail"}, "FAIL"},
		{"the second one not Ready", func(r *handoverRun) {
			r.After.Controllers[0].Status.Conditions[0].Status = corev1.ConditionFalse
		}, []string{"x03-controller-works fail", "x03-term-raised void"}, "FAIL"},
		{"no new term", func(r *handoverRun) {
			r.lab.TermsAfter = term(1, 1, "2026-12-19T10:00:05Z")
		}, []string{"x03-fence-first fail", "x03-sets-current fail", "x03-term-raised fail"}, "FAIL"},
		{"a set wanted at the old term", func(r *handoverRun) { r.lab.Sets[0].Spec.Term = 1 }, []string{"x03-sets-current fail"}, "FAIL"},
		{"the old term applied after the fence", func(r *handoverRun) { r.lab.Sets[0].Status.Term = 1 }, []string{"x03-sets-current fail"}, "FAIL"},
		{"an old revision applied", func(r *handoverRun) { r.lab.Sets[1].Status.Revision = 4 }, []string{"x03-sets-current fail"}, "FAIL"},
		{"a set that Kamailio does not hold", func(r *handoverRun) { r.lab.Sets[1].Status.ReadBack = "Mismatched" }, []string{"x03-sets-current fail"}, "FAIL"},
		{"another candidate", func(r *handoverRun) { r.lab.KamailioCandidates.After = cands(5, "1001:1002") }, []string{"x03-kamailio-kept fail"}, "FAIL"},
		{"one voip-controller", func(r *handoverRun) { r.both = r.both[:1] }, []string{"x03-precondition void"}, "INVALID"},
		{"the second one not running", func(r *handoverRun) { r.both[1].Status.Phase = corev1.PodPending }, []string{"x03-precondition void"}, "INVALID"},
		{"a third one takes over", func(r *handoverRun) { r.After.Controllers[0].UID = "u-c" }, []string{"x03-precondition void"}, "INVALID"},
		{"resumed after the call", func(r *handoverRun) { r.Marks["resume"] = r.Marks["stop"].Add(111 * time.Second) }, []string{"x03-precondition void"}, "INVALID"},
		{"resumed without a fence", func(r *handoverRun) { delete(r.Marks, "fenced") }, []string{"x03-precondition void"}, "INVALID"},
		{"resumed before the fence", func(r *handoverRun) { r.Marks["fenced"] = r.Marks["resume"].Add(time.Second) }, []string{"x03-precondition void"}, "INVALID"},
		{"stopped before the second one ran", func(r *handoverRun) { r.Marks["stop"] = r.Marks["side-by-side"].Add(-time.Second) }, []string{"x03-precondition void"}, "INVALID"},
		{"never resumed, and a relay Pod made again", func(r *handoverRun) {
			delete(r.Marks, "resume")
			r.After.Relays[0].UID = "remade"
		}, []string{"x03-old-leader-ended void", "x03-relays-kept fail", "x03-restart void"}, "FAIL"},
	} {
		r := goodHandover()
		tc.change(&r)
		obs, err := X03Handover(r.write(t))
		if got := notHeld(obs); err != nil || !slices.Equal(got, tc.want) || verdict(obs) != tc.verdict {
			t.Errorf("%s: X03Handover() = %v, %s, %v; want %v, %s: %v", tc.name, got, verdict(obs), err, tc.want, tc.verdict, obs)
		}
	}
}

// A file that is missing voids what is judged from it, with its name, and
// hides no relay Pod that was made again.
func TestX03HandoverUnread(t *testing.T) {
	t.Parallel()
	for file, want := range map[string][]string{
		"marks.tsv":                        {"x03-old-leader-ended", "x03-restart"},
		"controller-both.json":             {"x03-restart"},
		"controller-before.json":           {"x03-controller-works", "x03-old-leader-ended", "x03-term-raised"},
		"controller-after.json":            {"x03-controller-works", "x03-old-leader-ended", "x03-restart", "x03-term-raised"},
		"controller-old.log":               {"x03-old-leader-ended"},
		"controller-after.log":             {"x03-controller-works"},
		"handover/call/ua-a/out/pjsua.log": {"x03-call-kept", "x03-restart"},
		"handover/call/ua-b/out/pjsua.log": {"x03-call-kept", "x03-restart"},
		"handover/call/ua-b/out/rec.wav":   {"m15-heard-throughout"},
		"kamailio-sets-after.txt":          {"x03-kamailio-kept"},
		"controlterms-after.json":          {"x03-fence-first", "x03-sets-current", "x03-term-raised"},
		"setauthorities-after.json":        {"x03-fence-first", "x03-sets-current"},
	} {
		r := goodHandover()
		r.After.Relays[0].UID = "remade"
		dir := r.write(t)
		if err := os.Remove(filepath.Join(dir, file)); err != nil {
			t.Fatal(err)
		}
		obs, err := X03Handover(dir)
		var voids []string
		for _, k := range want {
			voids = append(voids, k+" void")
		}
		voids = append(voids, "x03-relays-kept fail")
		slices.Sort(voids)
		if got := notHeld(obs); err != nil || !slices.Equal(got, voids) || verdict(obs) != "FAIL" || !strings.Contains(fmt.Sprint(obs), filepath.Base(file)) {
			t.Errorf("X03Handover() without %s = %v, %s, %v; want %v, FAIL: %v", file, got, verdict(obs), err, voids, obs)
		}
	}
}
