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

package g0a

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/topology"
)

const (
	flushPatch = "    if (status == PJ_SUCCESS)\n        status = pj_file_flush(fport->fd);\n"
	jbPatch    = "+        { \"jb-init\",     1, 0, OPT_JB_INIT},\n"
)

// pjsuaInputs are the files of the pjsua image's build inputs.
var pjsuaInputs = map[string]string{"sbom.txt": "libc6\t2.41-12\tamd64\n", "flush-patch.txt": flushPatch, "jb-patch.txt": jbPatch,
	"configure-args.txt": "", "conf-backend.txt": "PJMEDIA_CONF_PARALLEL_BRIDGE_BACKEND\n",
	"config-site.sha256": strings.Repeat("ab", 32) + "  config_site.h\n"}

// tarOf is tar -cf - . of files.
func tarOf(t *testing.T, files map[string]string) string {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	if err := w.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := w.WriteHeader(&tar.Header{Name: "./" + name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// imageLabels are the labels of the image built for ref, which may also
// be one of the fake IDs of the image.
func imageLabels(ref string) string {
	l := map[string]string{"dra-voip.base": "docker.io/library/debian:trixie-slim@sha256:" + strings.Repeat("8a", 32),
		"dra-voip.apt-snapshot.debian": "20261130T210532Z", "dra-voip.apt-snapshot.debian-security": "20261130T220659Z",
		"dra-voip.upstream.version": "mr26.0.1.30", "dra-voip.upstream.commit": strings.Repeat("b7", 20),
		"dra-voip.sbom.sha256": strings.Repeat("cd", 32)}
	if slices.Contains([]string{PjsuaImage, fakeID(PjsuaImage), fakeID("old " + PjsuaImage), fakeID("new " + PjsuaImage)}, ref) {
		l["dra-voip.upstream.version"], l["dra-voip.upstream.commit"] = "2.18-9-g1ddb4e0f", strings.Repeat("1d", 20)
		l["dra-voip.upstream.patch"] = "wav_writer.c: pj_file_flush after each batch"
		l["dra-voip.upstream.patch.sha256"] = fmt.Sprintf("%x", sha256.Sum256([]byte(flushPatch)))
		l["dra-voip.upstream.jb-patch"] = "pjsua_app_config.c: --jb-init, --jb-min-pre, --jb-max-pre and --jb-discard"
		l["dra-voip.upstream.jb-patch.sha256"] = fmt.Sprintf("%x", sha256.Sum256([]byte(jbPatch)))
	}
	if slices.Contains([]string{NftHelperImage, fakeID(NftHelperImage)}, ref) {
		// Debian packages only: no upstream source.
		for k := range l {
			if strings.HasPrefix(k, "dra-voip.upstream.") {
				delete(l, k)
			}
		}
	}
	b, _ := json.Marshal(l)
	return string(b) + "\n"
}

// nftHelperSBOM is the fake nft-helper image's sbom.txt.
const nftHelperSBOM = "iproute2\t6.15.0-1\tamd64\nnftables\t1.1.3-1\tamd64\n"

// writeImageRecords writes the build records hack/build-images.sh would
// leave for the fake images.
func writeImageRecords(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, ref := range map[string]string{"pjsua": PjsuaImage, "rtpengine": RTPengineImage, "nft-helper": NftHelperImage} {
		writeFile(t, dir, name+".json", fmt.Sprintf(`{"image": %q, "imageID": %q, "buildLog": "x.log"}`, ref, fakeID(ref)))
	}
	return dir
}

func TestRecordBuildInputs(t *testing.T) {
	dir := runDir(t)
	s, err := runSession(t.Context(), m01Deps(t, m01Host(t)), topology.G0a(), dir, "r1", m01)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range pjsuaInputs {
		if b, err := os.ReadFile(filepath.Join(dir, "images/pjsua", name)); err != nil || string(b) != want {
			t.Errorf("images/pjsua/%s = %q, %v; want %q", name, b, err, want)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "images/rtpengine/sbom.txt")); err != nil || len(b) == 0 {
		t.Errorf("images/rtpengine/sbom.txt = %q, %v", b, err)
	}
	var names []string
	for _, im := range s.Setup.Images {
		names = append(names, im.Name)
		if im.ID != "sha256:"+fakeID(im.Ref) {
			t.Errorf("image %s has ID %s", im.Ref, im.ID)
		}
	}
	if !slices.Equal(names, []string{"rtpengine", "kamailio", "pjsua"}) || s.Setup.Images[2].Labels["dra-voip.upstream.patch"] == "" {
		t.Errorf("images %+v", s.Setup.Images)
	}
	if len(s.Problems) > 0 {
		t.Errorf("problems %q", s.Problems)
	}
}

func TestImagesMismatch(t *testing.T) {
	// The pjsua image was built again after its build record; the
	// rtpengine record is gone.
	d := m01Deps(t, m01Host(t))
	writeFile(t, d.records, "pjsua.json", fmt.Sprintf(`{"image": %q, "imageID": %q}`, PjsuaImage, fakeID("older")))
	if err := os.Remove(filepath.Join(d.records, "rtpengine.json")); err != nil {
		t.Fatal(err)
	}
	s, err := runSession(t.Context(), d, topology.G0a(), runDir(t), "r1", m01)
	if err != nil {
		t.Fatal(err)
	}
	has := func(parts ...string) bool {
		return slices.ContainsFunc(s.Problems, func(p string) bool {
			return !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(p, part) })
		})
	}
	if len(s.Problems) != 2 || !has(PjsuaImage, fakeID("older"), fakeID(PjsuaImage)) || !has(RTPengineImage, "rtpengine.json") {
		t.Errorf("problems %q", s.Problems)
	}

	// docker prints IDs with sha256:, as the records do not.
	records := writeImageRecords(t)
	if p := recordProblem(records, "pjsua", PjsuaImage, "sha256:"+fakeID(PjsuaImage)); p != "" {
		t.Errorf("recordProblem with a docker ID = %q", p)
	}
	if p := recordProblem(records, "pjsua", RTPengineImage, fakeID(PjsuaImage)); !strings.Contains(p, PjsuaImage) {
		t.Errorf("recordProblem for another image = %q", p)
	}
}

func TestPatchContent(t *testing.T) {
	for file, label := range map[string]string{"flush-patch.txt": "dra-voip.upstream.patch.sha256", "jb-patch.txt": "dra-voip.upstream.jb-patch.sha256"} {
		inputs := maps.Clone(pjsuaInputs)
		inputs[file] = "something else\n"
		f := m01Host(t).on("run --pull=never --name dravoip-g0a-inputs-pjsua", fixed(tarOf(t, inputs), nil))
		wantErr(t, runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01), file, label)
		callsInOrder(t, f.calls(), "rm -f dravoip-g0a-inputs-pjsua")
		if slices.ContainsFunc(f.calls(), func(c string) bool { return strings.HasPrefix(c, "network create") }) {
			t.Errorf("the run went on with a %s that is not the labeled one", file)
		}
	}

	// An entry with a path is refused.
	f := m01Host(t).on("run --pull=never --name dravoip-g0a-inputs-rtpengine", fixed(tarOf(t, map[string]string{"x/../../y": "z"}), nil))
	wantErr(t, runM01(t.Context(), m01Deps(t, f), runDir(t), "r1", m01), "inputs-rtpengine", "x/../../y")
}
