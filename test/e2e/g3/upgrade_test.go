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
