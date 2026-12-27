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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// b03Modes are B03's variants and the options that install KubeVoIP for
// each.
var b03Modes = map[string]string{"service": "kubevoip", "hostnetwork": "kubevoip=hostnetwork"}

// B03 judges a run of B03 on the lab. b03-ours-kept holds when the call
// through our relay had no gap over sip.MaxGap while KubeVoIP added and
// removed a relay on its worker. The rest is measured: b03-kubevoip-kept
// holds once it is known what came of the call through KubeVoIP while we
// added and removed relays, b03-sockets once the sockets of both sides are
// known, and for the variant hostnetwork b03-second-relay once KubeVoIP's
// second relay on a worker has a scheduling event. Their reasons say what
// was seen.
func B03(dir string) ([]g1.Observation, error) {
	var plan struct{ Mode string }
	if err := readJSON(filepath.Join(dir, "plan.json"), &plan); err != nil {
		return nil, err
	}
	install, err := installed(dir)
	if err != nil {
		return nil, err
	}
	option, ok := b03Modes[plan.Mode]
	if !ok || plan.Mode != filepath.Base(dir) || !slices.Contains(install, option) {
		return nil, fmt.Errorf("plan.json has mode %q in %s, installed with %q", plan.Mode, dir, install)
	}
	obs := []g1.Observation{
		b03Call(filepath.Join(dir, "ours"), "b03-ours-kept", addition{}),
		b03Call(filepath.Join(dir, "kubevoip"), "b03-kubevoip-kept", addition{measures: true}),
		b03Sockets(dir, plan.Mode),
	}
	if plan.Mode == "hostnetwork" {
		obs = append(obs, secondRelay(dir))
	}
	return obs, nil
}

// b03Call judges the call in dir from the first step of the change beside
// it on. A change that did not come to its end voids it, but for a gap.
func b03Call(dir, kind string, a addition) g1.Observation {
	b, err := os.ReadFile(filepath.Join(dir, "changes.tsv"))
	steps := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	first, _, _ := strings.Cut(steps[0], "\t")
	since, perr := time.Parse(time.RFC3339Nano, first)
	switch {
	case err != nil:
		return a.observe(kind, nil, []string{err.Error()})
	case perr != nil:
		return a.observe(kind, nil, []string{fmt.Sprintf("when the change began: %v", perr)})
	case !strings.HasSuffix(string(b), "\tremoved\n"):
		return a.callKept(dir, kind, since, fmt.Sprintf("the change beside the call did not end, its last step was %q", steps[len(steps)-1]))
	}
	return a.callKept(dir, kind, since)
}

// b03Sockets looks at the sockets on worker-b while KubeVoIP had a relay
// there beside our relay-2: each side must show an rtpengine, KubeVoIP's
// in its Pod's network namespace in the mode service.
func b03Sockets(dir, mode string) g1.Observation {
	const kind = "b03-sockets"
	b, err := os.ReadFile(filepath.Join(dir, "ours", "sockets", "worker-b-added.txt"))
	if err != nil {
		return g1.NewObservation(kind, nil, []string{err.Error()})
	}
	host, pods, _ := strings.Cut(string(b), "# pod ")
	kubevoip := pods
	if mode == "hostnetwork" {
		kubevoip = host
	}
	var voids []string
	// KubeVoIP's relay takes NG on UDP port 2223 of every address. Ours
	// takes it on TCP, and shows the media ports of the call.
	if !socket(host, "10.77.0.12:") {
		voids = append(voids, "worker-b shows no socket of our relay's rtpengine")
	}
	if !socket(kubevoip, "0.0.0.0:2223") {
		voids = append(voids, "worker-b shows no NG socket of KubeVoIP's rtpengine")
	}
	return g1.NewObservation(kind, nil, voids)
}

// socket reports whether a line of ss in s has an rtpengine's socket whose
// local address starts with addr.
func socket(s, addr string) bool {
	return slices.ContainsFunc(strings.Split(s, "\n"), func(l string) bool {
		f := strings.Fields(l)
		return len(f) > 3 && strings.HasPrefix(f[3], addr) && strings.Contains(l, `"rtpengine"`)
	})
}

// secondRelay gives what the scheduler said of KubeVoIP's second relay on
// a worker.
func secondRelay(dir string) g1.Observation {
	const kind = "b03-second-relay"
	var l corev1.EventList
	if err := readJSON(filepath.Join(dir, "scheduling.json"), &l); err != nil {
		return g1.NewObservation(kind, nil, []string{err.Error()})
	}
	if len(l.Items) == 0 {
		return g1.NewObservation(kind, nil, []string{"scheduling.json has no event"})
	}
	return addition{measures: true}.observe(kind, []string{"it was not placed: " + l.Items[0].Message}, nil)
}
