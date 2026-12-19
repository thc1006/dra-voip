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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// kamailioPod is where the path run keeps the Kamailio Pod's JSON at the call.
const kamailioPod = "kamailio-pod-at-call.json"

// Record is the G2 record of the formal run in call, from the path run in
// dir, with the files it names, which it copies to call/g2: the executor
// image the Kamailio Pod ran, the SHA-256 of the UA list the chart got,
// the lines of g2.cfg's guards and 403 replies in Kamailio's log, and the
// SetAuthorities and ControlTerms at the call.
func Record(dir, call string) (*runjson.G2, []runjson.File, error) {
	g := &runjson.G2{WitnessSource: "kamailio", GuardLines: map[string]int64{}}
	pod, err := os.ReadFile(filepath.Join(dir, kamailioPod))
	if err != nil {
		return nil, nil, err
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
		return nil, nil, fmt.Errorf("%s: %w", kamailioPod, err)
	}
	// kubectl logs without --previous has only the last container's lines.
	for _, c := range p.Status.ContainerStatuses {
		if c.Name == "kamailio" && c.RestartCount > 0 {
			return nil, nil, fmt.Errorf("container kamailio restarted %d times, so its log may lack guard lines", c.RestartCount)
		}
	}
	i := slices.IndexFunc(cs, func(c g0b.RunningImage) bool { return c.Container == "executor" && c.PodImageID != "" })
	if i < 0 {
		return nil, nil, fmt.Errorf("%s has no image ID of container executor", kamailioPod)
	}
	// kind loads images without a repo digest, and kubelet then gives the image ID alone.
	_, digest, ok := strings.Cut(cs[i].PodImageID, "@")
	if !ok {
		digest = cs[i].PodImageID
	}
	g.ExecutorImage = runjson.PodImage{Ref: cs[i].ImageRef, Digest: runjson.ImageID(digest)}
	ua, err := os.ReadFile(filepath.Join(dir, "ua.list"))
	if err != nil {
		return nil, nil, err
	}
	g.UAListSHA256 = runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(ua)))
	log, err := os.ReadFile(filepath.Join(dir, "summary", "kamailio-kamailio.log"))
	if err != nil {
		return nil, nil, err
	}
	// g2path.sh keeps an empty log when kubectl logs fails.
	if !strings.Contains(string(log), "<script>: G2-READY") {
		return nil, nil, errors.New("kamailio-kamailio.log has no G2-READY line, so its guard lines cannot be counted")
	}
	for _, k := range runjson.G2Guards {
		g.GuardLines[k] = int64(strings.Count(string(log), "<script>: "+k))
	}
	g.Replies403 = int64(strings.Count(string(log), "<script>: G2-FORBIDDEN"))
	var files []runjson.File
	for _, p := range []pathFile{{"g2-setauthorities", "api-snapshot", "setauthorities-at-call.json"}, {"g2-controlterms", "api-snapshot", "controlterms-at-call.json"}} {
		b, err := os.ReadFile(filepath.Join(dir, p.path))
		var f runjson.File
		if err == nil {
			f, err = keep(call, p, b)
		}
		if err != nil {
			return nil, nil, err
		}
		files = append(files, f)
	}
	g.SetAuthority, g.ControlTerm = files[0].ID, files[1].ID
	return g, files, nil
}
