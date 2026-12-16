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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func systemPod(app, name, image string) corev1.Pod {
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "dra-voip-system", Name: name, Labels: map[string]string{"app.kubernetes.io/name": app}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Image: image}}}}
}

// stepCluster is X03's cluster, its relays on the base's image, with
// dra-voip-node on w and w2 and voip-controller running images.
func stepCluster(images [2]string) Cluster {
	c := cluster(controllerPod("c", 0))
	for i := range c.Relays {
		c.Relays[i].Spec.Containers = []corev1.Container{{Name: "relay", Image: "relay@sha256:b"}}
	}
	c.Relays = append(c.Relays, systemPod("dra-voip-node", "node-w", images[0]), systemPod("dra-voip-node", "node-w2", images[0]),
		systemPod("voip-controller", "vc-c", images[1]))
	return c
}

var baseImages, headImages = [2]string{"node@sha256:b", "vc@sha256:b"}, [2]string{"node@sha256:h", "vc@sha256:h"}

// upgraded is a run from base to head in which each step ran from 20 s to
// 90 s into its lossless call of 180 s, and nothing else changed.
func upgraded(base, head [2]string) Upgrade {
	u := Upgrade{Base: base, Head: head, Marks: map[string]time.Time{}, Calls: map[string]runjson.Run{}, After: map[string]Cluster{}}
	u.Before = stepCluster(u.Base)
	for i, s := range upgradeSteps {
		start := time.Unix(int64(1000+300*i), 0)
		var c runjson.Run
		c.Start, c.End = start, start.Add(185*time.Second)
		c.NGRequests = []runjson.NGRequest{{At: start.Add(time.Second), Command: "answer"}, {At: start.Add(180 * time.Second), Command: "delete"}}
		c.Smoke = []runjson.SmokeCheck{{Name: "run", OK: true}}
		c.Directions = []runjson.Direction{{From: "ua-a", To: "ua-b", Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 9000}}},
			{From: "ua-b", To: "ua-a", Loss: runjson.DirectionLoss{EndToEnd: runjson.LossResult{Denominator: 9000}}}}
		u.Calls[s.name] = c
		u.Marks[s.name], u.Marks[s.name+"-done"] = start.Add(20*time.Second), start.Add(90*time.Second)
		images := u.Base
		if s.head {
			images = u.Head
		}
		u.After[s.name] = stepCluster(images)
	}
	return u
}

func TestUpgradePrecondition(t *testing.T) {
	same := upgraded(baseImages, baseImages)
	sameNode := upgraded(baseImages, [2]string{baseImages[0], headImages[1]})
	sameController := upgraded(baseImages, [2]string{headImages[0], baseImages[1]})
	twoControllers := upgraded(baseImages, headImages)
	c2 := twoControllers.After["rollback"]
	c2.Relays = append(c2.Relays, systemPod("voip-controller", "vc-d", baseImages[1]))
	twoControllers.After["rollback"] = c2
	late := upgraded(baseImages, headImages)
	late.Marks["rollback-done"] = late.Calls["rollback"].NGRequests[1].At.Add(time.Second)
	unmarked := upgraded(baseImages, headImages)
	delete(unmarked.Marks, "upgrade-2")
	lost := upgraded(baseImages, headImages)
	lost.Calls["upgrade"].Smoke[0] = runjson.SmokeCheck{Name: "capture drops"}
	headFirst := upgraded(baseImages, headImages)
	headFirst.Before = stepCluster(headFirst.Head)
	stayed := upgraded(baseImages, headImages)
	stayed.After["upgrade-2"] = stepCluster(stayed.Base)
	// The rollback took dra-voip-node back but not voip-controller.
	half := upgraded(baseImages, headImages)
	half.After["rollback"] = stepCluster([2]string{half.Base[0], half.Head[1]})
	noController := upgraded(baseImages, headImages)
	c := stepCluster(noController.Head)
	c.Relays = c.Relays[:len(c.Relays)-1]
	noController.After["upgrade"] = c
	noNode := upgraded(baseImages, headImages)
	c = stepCluster(noNode.Base)
	c.Relays = append(c.Relays[:3], c.Relays[5])
	noNode.After["rollback"] = c
	for _, tc := range []struct {
		name string
		u    Upgrade
		want runjson.JudgmentResult
	}{
		{name: "each step during its call, with its build", u: upgraded(baseImages, headImages), want: "holds"},
		{name: "the base is HEAD", u: same, want: "void"},
		{name: "the base's dra-voip-node is HEAD's", u: sameNode, want: "void"},
		{name: "the base's voip-controller is HEAD's", u: sameController, want: "void"},
		{name: "two voip-controller Pods after the rollback", u: twoControllers, want: "void"},
		{name: "the rollback ended after its call", u: late, want: "void"},
		{name: "no mark of the second upgrade", u: unmarked, want: "void"},
		{name: "the upgrade's call lost its capture", u: lost, want: "void"},
		{name: "HEAD's build before the first step", u: headFirst, want: "void"},
		{name: "the base's build after the second upgrade", u: stayed, want: "void"},
		{name: "HEAD's voip-controller after the rollback", u: half, want: "void"},
		{name: "no voip-controller after the upgrade", u: noController, want: "void"},
		{name: "no dra-voip-node after the rollback", u: noNode, want: "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UpgradePrecondition(tc.u); got.Result != tc.want {
				t.Errorf("UpgradePrecondition() = %s %q, want %s", got.Result, got.Reasons, tc.want)
			}
		})
	}
}

// writeUpgrade writes the files of upgrade.sh for u.
func writeUpgrade(t *testing.T, u Upgrade) string {
	t.Helper()
	dir := t.TempDir()
	writeCluster(t, dir, "before", u.Before)
	var marks strings.Builder
	for name, at := range u.Marks {
		fmt.Fprintf(&marks, "%s\t%d.%09d\n", name, at.Unix(), at.Nanosecond())
	}
	files := map[string]string{"marks.tsv": marks.String(),
		"digests-base.txt": u.Base[0] + "\n" + u.Base[1] + "\nrelay@sha256:b\n",
		"digests.txt":      u.Head[0] + "\n" + u.Head[1] + "\nrelay@sha256:h\nrtpengine@sha256:r\n"}
	for name, call := range u.Calls {
		writeCluster(t, dir, name, u.After[name])
		b, err := json.Marshal(call)
		if err != nil {
			t.Fatal(err)
		}
		files["call-"+name+"/run.json"] = string(b)
	}
	for name, s := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestJudgeUpgrade(t *testing.T) {
	obs, err := JudgeUpgrade(writeUpgrade(t, upgraded(baseImages, headImages)))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"upgrade-precondition", "upgrade-media-upgrade", "upgrade-media-rollback", "upgrade-media-upgrade-2"}
	if len(obs) != len(want) {
		t.Fatalf("JudgeUpgrade() = %d observations %+v, want %q", len(obs), obs, want)
	}
	for i, o := range obs {
		if o.Kind != want[i] || o.Result != "holds" {
			t.Errorf("observation %d = %s %s %q, want %s holds", i, o.Kind, o.Result, o.Reasons, want[i])
		}
	}

	u := upgraded(baseImages, headImages)
	c := u.Calls["rollback"]
	c.Directions[1].Loss.EndToEnd.Lost = 3
	if obs, err = JudgeUpgrade(writeUpgrade(t, u)); err != nil || verdict(obs) != "FAIL" || obs[2].Result != "fail" {
		t.Errorf("JudgeUpgrade() of a rollback whose call lost 3 packets = %s %+v, %v, want FAIL by upgrade-media-rollback", verdict(obs), obs, err)
	}

	dir := writeUpgrade(t, upgraded(baseImages, headImages))
	if err := os.Remove(filepath.Join(dir, "call-upgrade-2", "run.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := JudgeUpgrade(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("JudgeUpgrade() without the second upgrade's call = %v, want %v", err, fs.ErrNotExist)
	}
	if err := os.WriteFile(filepath.Join(dir, "digests.txt"), []byte("node@sha256:h\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := JudgeUpgrade(dir); err == nil || !strings.Contains(err.Error(), "1 images") {
		t.Errorf("JudgeUpgrade() with one image of HEAD = %v, want an error on 1 images", err)
	}
}
