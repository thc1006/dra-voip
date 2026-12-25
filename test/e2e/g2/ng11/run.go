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

package ng11

import (
	"errors"
	"os"
	"path/filepath"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// DeleteDelay judges a run of NG11 whose call hung up before the drain.
func DeleteDelay(dir string) ([]g1.Observation, error) { return judge("delete-delay", dir) }

// Early judges a run of NG11 whose call rang when the drain began.
func Early(dir string) ([]g1.Observation, error) { return judge("early", dir) }

// judge judges a run of variant from the files its driver left in dir,
// named as in a gate fault run, and dialogs.log.
func judge(variant, dir string) ([]g1.Observation, error) {
	call, cerr := gatefault.ReadLine(filepath.Join(dir, "x-call-id"))
	epoch, eerr := gatefault.ReadLine(filepath.Join(dir, "r-epoch"))
	relayLog, lerr := os.ReadFile(filepath.Join(dir, "relay-R.log"))
	closed, oerr := gatefault.ReadClosed(relayLog, epoch)
	if err := errors.Join(cerr, eerr, lerr, oerr); err != nil {
		return nil, err
	}
	l := gatefault.Late{Closed: closed, Drained: gatefault.DrainedAt(relayLog, epoch)}
	l.Backend, l.BackendErr = gatefault.ReadBackend(dir)
	samples, derr := dialogs(dir, epoch)
	obs := []g1.Observation{read("ng11-dialogs", dir, derr), held(variant, call, samples, l), released(call, samples, l)}
	var pod corev1.Pod
	perr := g2.ReadJSON(dir, "relay-pod.json", &pod)
	common, err := gatefault.Common(dir, gatefault.Installed(pod))
	return append(append(obs, common...), read("ng11-image-files", dir, errors.Join(perr, err))), nil
}

// dialogs returns the samples of R's calls in dir's dialogs.log.
func dialogs(dir, epoch string) ([]sample, error) {
	var claim metav1.PartialObjectMetadata
	if err := g2.ReadJSON(dir, "r-claim.json", &claim); err != nil {
		return nil, err
	}
	if claim.UID == "" {
		return nil, errors.New("r-claim.json has no UID")
	}
	b, err := os.ReadFile(filepath.Join(dir, "dialogs.log"))
	if err != nil {
		return nil, err
	}
	return readSamples(b, string(claim.UID), epoch)
}

// read judges kind, void when err says that a file in dir could not be
// read whole.
func read(kind, dir string, err error) g1.Observation {
	var voids []string
	if err != nil {
		voids = append(voids, g0a.MaskText(dir, err.Error()))
	}
	return g1.NewObservation(kind, nil, voids)
}
