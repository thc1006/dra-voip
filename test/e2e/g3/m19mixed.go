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
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
)

// m19Relays are the relays of m19-mixed in the order that they start, with
// what the image of each must have in its name.
var m19Relays = []struct{ name, image string }{
	{"relay-2", "/rtpengine-26.3@"}, {"relay-1", "/rtpengine@"}, {"relay-3", "/rtpengine-26.3@"},
}

// m19Mixed judges a run of sipcaselab.sh's m19-mixed in dir: ua-a's call
// through relay-1, ua-c's through relay-2, and the relays' images.
func m19Mixed(dir string) ([]g1.Observation, error) {
	acts, noMarks := marks(filepath.Join(dir, "marks.tsv"))
	obs, _, err := sip.ReadM19Mixed(dir, oracleG0b, "g0b", acts["bye"])
	if err != nil {
		return nil, err
	}
	images, noImages := readImages(filepath.Join(dir, "images.tsv"))
	return append(obs, m19Kept(dir, images, noImages), m19Precondition(images, acts, errors.Join(noMarks, noImages))), nil
}

// chartImage is the RTPengine image that voip-controller gave new relays
// from at on.
type chartImage struct {
	image string
	at    time.Time
}

// readImages reads m19mixed.sh's images.tsv: a relay, the image that new
// relays had before it started, and seconds since the epoch on each line. It
// returns the other lines with the error of a bad one.
func readImages(file string) (map[string]chartImage, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	out := map[string]chartImage{}
	for l := range strings.Lines(string(b)) {
		line, whole := strings.CutSuffix(l, "\n")
		f := strings.Split(line, "\t")
		sec, perr := strconv.ParseFloat(f[len(f)-1], 64)
		if !whole || len(f) != 3 || perr != nil {
			err = fmt.Errorf("images.tsv: bad line %q", l)
			continue
		}
		out[f[0]] = chartImage{f[1], time.Unix(0, int64(sec*1e9)).UTC()}
	}
	return out, err
}

// m19Kept is m19-relays: each relay ran the image that new relays had when
// it started, and kept its Pod and container to the end of the run.
func m19Kept(dir string, images map[string]chartImage, unread error) g1.Observation {
	var fails, voids []string
	if unread != nil {
		voids = append(voids, unread.Error())
	}
	for _, r := range m19Relays {
		ready, err := relayRun(filepath.Join(dir, "pods", r.name+"-ready.json"))
		if err != nil {
			voids = append(voids, err.Error())
			continue
		}
		switch want, ok := images[r.name]; {
		case ok && ready.image != want.image:
			fails = append(fails, fmt.Sprintf("%s has the image %q, and new relays had %q", r.name, ready.image, want.image))
		case !ok && unread == nil:
			voids = append(voids, "images.tsv has no image for "+r.name)
		}
		end, err := relayRun(filepath.Join(dir, "pods", r.name+"-end.json"))
		if err != nil {
			voids = append(voids, err.Error())
		} else if end != ready {
			fails = append(fails, fmt.Sprintf("%s was %+v and is %+v", r.name, ready, end))
		}
	}
	return g1.NewObservation("m19-relays", fails, voids)
}

// container is a relay's Pod and the run of its container relay.
type container struct {
	pod, image, id string
	restarts       int32
}

// relayRun reads the container of the relay whose Pod is in file.
func relayRun(file string) (container, error) {
	var pod corev1.Pod
	if err := readJSON(file, &pod); err != nil {
		return container{}, err
	}
	c := container{pod: string(pod.UID)}
	for _, s := range pod.Spec.Containers {
		if s.Name == "relay" {
			c.image = s.Image
		}
	}
	for _, s := range pod.Status.ContainerStatuses {
		if s.Name == "relay" {
			c.id, c.restarts = s.ContainerID, s.RestartCount
		}
	}
	if c.pod == "" || c.image == "" || c.id == "" {
		return c, fmt.Errorf("%s has no Pod with a container relay that ran", file)
	}
	return c, nil
}

// m19Precondition is m19-precondition: the driver changed the image from
// RTPengine 26.3 to 26.0 and back, triggered one re-INVITE of ua-c's call
// before the change back and one after it, and then the BYE. acts are the
// times of the triggers. What became of the call is m19-held-sip's to judge.
func m19Precondition(images map[string]chartImage, acts map[string]time.Time, unread error) g1.Observation {
	var voids []string
	if unread != nil {
		voids = append(voids, unread.Error())
	}
	for _, r := range m19Relays {
		if i, ok := images[r.name]; ok && !strings.Contains(i.image, r.image) {
			voids = append(voids, fmt.Sprintf("new relays had the image %q before %s, want %s", i.image, r.name, strings.Trim(r.image, "/@")))
		}
	}
	var last time.Time
	for _, e := range []struct {
		what string
		at   time.Time
	}{
		{"RTPengine 26.3 for relay-2", images["relay-2"].at}, {"RTPengine 26.0 for relay-1", images["relay-1"].at},
		{"trigger of ua-c's first re-INVITE", acts["reinvite-1"]}, {"RTPengine 26.3 for relay-3", images["relay-3"].at},
		{"trigger of ua-c's second re-INVITE", acts["reinvite-2"]}, {"trigger of ua-c's BYE", acts["bye"]},
	} {
		switch {
		case e.at.IsZero():
			voids = append(voids, "no "+e.what)
		case e.at.Before(last):
			voids = append(voids, fmt.Sprintf("%s at %s came before what it had to follow", e.what, e.at.Format("15:04:05.000")))
		default:
			last = e.at
		}
	}
	return g1.NewObservation("m19-precondition", nil, voids)
}
