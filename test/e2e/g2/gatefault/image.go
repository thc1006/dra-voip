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

package gatefault

import (
	"fmt"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// imageChecked judges gatefault-image: the relay Pod ran the image the
// driver loaded, digest loaded, by its imageID ran, and that image's
// voip-relay, whose build info is bi, is a dravoip_faults build of commit
// from a clean tree, with sbom.txt its go version -m.
func imageChecked(bi *debug.BuildInfo, sbom []byte, loaded, ran, commit string) g1.Observation {
	set := map[string]string{}
	for _, s := range bi.Settings {
		set[s.Key] = s.Value
	}
	var voids []string
	if !slices.Contains(strings.Split(set["-tags"], ","), "dravoip_faults") {
		voids = append(voids, fmt.Sprintf("voip-relay was built with tags %q, without dravoip_faults", set["-tags"]))
	}
	if set["vcs.revision"] != commit {
		voids = append(voids, fmt.Sprintf("voip-relay was built from commit %q, not %s", set["vcs.revision"], commit))
	}
	if set["vcs.modified"] != "false" {
		voids = append(voids, fmt.Sprintf("voip-relay was built with vcs.modified %q", set["vcs.modified"]))
	}
	if _, digest, _ := strings.Cut(ran, "@"); digest != loaded && ran != loaded {
		voids = append(voids, fmt.Sprintf("the relay Pod ran %s, not the faults image %s", ran, loaded))
	}
	if string(sbom) != versionM(bi) {
		voids = append(voids, "the image's sbom.txt is not its voip-relay's go version -m")
	}
	return g1.NewObservation("gatefault-image", nil, voids)
}

// versionM is what go version -m prints for a binary named voip-relay
// with build info bi.
func versionM(bi *debug.BuildInfo) string {
	mod := *bi
	mod.GoVersion = ""
	return "voip-relay: " + bi.GoVersion + "\n\t" + strings.ReplaceAll(strings.TrimSuffix(mod.String(), "\n"), "\n", "\n\t") + "\n"
}
