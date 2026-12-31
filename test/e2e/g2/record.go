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

package g2

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// kamailioPod is where the path run keeps the Kamailio Pod's JSON at the call.
const kamailioPod = "kamailio-pod-at-call.json"

// ErrKamailioLog is a Kamailio log that Record cannot count the guard
// lines of: missing, or one that g1.CountGuards refuses.
var ErrKamailioLog = errors.New("the Kamailio log cannot be counted")

// KamailioRecord is what the G2 records of all calls of the run in dir
// share: the executor image the Kamailio Pod ran, the SHA-256 of the UA list
// the chart got, and the lines of g2.cfg's guards and 403 replies in
// Kamailio's log. When only that log cannot be counted, it returns the rest
// and ErrKamailioLog.
func KamailioRecord(dir string) (*runjson.G2, error) {
	g := &runjson.G2{WitnessSource: "kamailio"}
	pod, err := os.ReadFile(filepath.Join(dir, kamailioPod))
	if err != nil {
		return nil, err
	}
	cs, err := g0b.PodContainers(pod)
	var p struct {
		Status struct {
			ContainerStatuses []struct {
				Name         string
				RestartCount int
			}
		}
	}
	if err == nil {
		err = json.Unmarshal(pod, &p)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", kamailioPod, err)
	}
	// kubectl logs without --previous has only the last container's lines.
	for _, c := range p.Status.ContainerStatuses {
		if c.Name == "kamailio" && c.RestartCount > 0 {
			return nil, fmt.Errorf("container kamailio restarted %d times, so its log may lack guard lines", c.RestartCount)
		}
	}
	i := slices.IndexFunc(cs, func(c g0b.RunningImage) bool { return c.Container == "executor" && c.PodImageID != "" })
	if i < 0 {
		return nil, fmt.Errorf("%s has no image ID of container executor", kamailioPod)
	}
	// kind loads images without a repo digest, and kubelet then gives the image ID alone.
	_, digest, ok := strings.Cut(cs[i].PodImageID, "@")
	if !ok {
		digest = cs[i].PodImageID
	}
	g.ExecutorImage = runjson.PodImage{Ref: cs[i].ImageRef, Digest: runjson.ImageID(digest)}
	ua, err := os.ReadFile(filepath.Join(dir, "ua.list"))
	if err != nil {
		return nil, err
	}
	g.UAListSHA256 = runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(ua)))
	log, logErr := os.ReadFile(filepath.Join(dir, "summary", "kamailio-kamailio.log"))
	if logErr == nil {
		var n403 int64
		if g.GuardLines, n403, logErr = g1.CountGuards(log); logErr == nil {
			g.Replies403 = &n403
		}
	}
	if logErr != nil {
		return g, fmt.Errorf("%w: %w", ErrKamailioLog, logErr)
	}
	return g, nil
}

// controlFiles are the SetAuthorities and the ControlTerms at the call.
var controlFiles = []pathFile{{"g2-setauthorities", "api-snapshot", "setauthorities-at-call.json"}, {"g2-controlterms", "api-snapshot", "controlterms-at-call.json"}}

// controlObjects returns which of controlFiles in dir cannot be read or
// does not list objects of its kind alone.
func controlObjects(dir string) error {
	var errs []error
	for i, kind := range []string{"SetAuthority", "ControlTerm"} {
		name := controlFiles[i].path
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			err = g1.HasKind(b, kind)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// Record is the G2 record of the formal run in call, from the path run in
// dir, with the files it names, which it copies to call/g2: KamailioRecord's,
// with the SetAuthorities and ControlTerms at the call. When only Kamailio's
// log cannot be counted, it returns the rest of the record, without the
// counts, and ErrKamailioLog.
func Record(dir, call string) (*runjson.G2, []runjson.File, error) {
	g, logErr := KamailioRecord(dir)
	if g == nil {
		return nil, nil, logErr
	}
	var files []runjson.File
	for _, p := range controlFiles {
		b, err := os.ReadFile(filepath.Join(dir, p.path))
		var f runjson.File
		if err == nil {
			f, err = keep(call, p, bytes.NewReader(b))
		}
		if err != nil {
			return nil, nil, err
		}
		files = append(files, f)
	}
	g.SetAuthority, g.ControlTerm = files[0].ID, files[1].ID
	return g, files, logErr
}
