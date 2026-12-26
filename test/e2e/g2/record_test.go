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
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestRecord(t *testing.T) {
	digest := "sha256:" + strings.Repeat("7", 64)
	log := "1(7) NOTICE: <script>: G2-READY\n" +
		"1(7) WARNING: <script>: G2-SHARED-ADDRESS ea=10.89.0.3 ci=c1\n" +
		"1(7) WARNING: <script>: G2-SHARED-ADDRESS ea=10.89.0.3 ci=c2\n" +
		"1(7) WARNING: <script>: G2-FORBIDDEN src=udp:10.77.0.23:5060 ci=c3\n"
	pod := func(imageID string, restarts int) string {
		return `{"metadata": {"name": "kamailio-1", "uid": "u1"}, "spec": {"containers": [{"name": "kamailio", "image": "k"},
			{"name": "executor", "image": "localhost/dra-voip/voip-kamailio-executor:8af70056399c"}]},
			"status": {"containerStatuses": [{"name": "kamailio", "containerID": "containerd://c0", "restartCount": ` + fmt.Sprint(restarts) + `,
				"imageID": "sha256:` + strings.Repeat("1", 64) + `"}, {"name": "executor", "containerID": "containerd://c1", "imageID": "` + imageID + `"}]}}`
	}
	for _, tc := range []struct {
		name, imageID string
		restarts      int    // of the kamailio container
		log           string // Kamailio's log, if not log
		drop          string // a file of the path run left out
		want          string // in the error
		counted       bool   // whether the rest of the record comes with the error
	}{
		{name: "a repo digest", imageID: "localhost/dra-voip/voip-kamailio-executor@" + digest},
		{name: "a bare image ID", imageID: digest},
		{name: "no Pod", imageID: digest, drop: kamailioPod, want: kamailioPod},
		{name: "no Kamailio log", imageID: digest, drop: "summary/kamailio-kamailio.log", want: "kamailio-kamailio.log", counted: true},
		{name: "an empty Kamailio log", imageID: digest, log: " ", want: "no G2-READY line", counted: true},
		{name: "a Kamailio log not read whole", imageID: digest, log: "1(7) NOTICE: <script>: G2-READY\nfailed to open log file \"/var/log/pods/k/0.log\"",
			want: "kubelet did not read all of the log", counted: true},
		{name: "Kamailio restarted", imageID: digest, restarts: 1, want: "restarted 1 times"},
		{name: "no executor status", imageID: "", want: "no image ID of container executor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			call := filepath.Join(dir, "call")
			files := map[string]string{"ua.list": "1 10.77.0.21 32 5060\n", "summary/kamailio-kamailio.log": cmp.Or(tc.log, log),
				"setauthorities-at-call.json": `{"items": []}`, "controlterms-at-call.json": `{"items": []}`, kamailioPod: pod(tc.imageID, tc.restarts)}
			delete(files, tc.drop)
			for name, b := range files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			g, kept, err := Record(dir, call)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) || errors.Is(err, ErrKamailioLog) != tc.counted {
					t.Errorf("Record() = %v, want %q in the error, ErrKamailioLog %v", err, tc.want, tc.counted)
				}
				// Only the log failed: the rest of the record is there, without counts.
				if tc.counted && (g == nil || g.GuardLines != nil || g.Replies403 != nil || g.ExecutorImage.Digest != runjson.ImageID(digest) ||
					g.UAListSHA256 == "" || g.ControlTerm != "g2-controlterms" || len(kept) != 2) {
					t.Errorf("Record() = %+v, %d files; want the record without counts and both snapshots", g, len(kept))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := runjson.G2{WitnessSource: "kamailio",
				ExecutorImage: runjson.PodImage{Ref: "localhost/dra-voip/voip-kamailio-executor:8af70056399c", Digest: runjson.ImageID(digest)},
				UAListSHA256:  runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256([]byte(files["ua.list"])))),
				GuardLines:    map[string]int64{"G2-EVIDENCE-SOURCE": 0, "G2-SHARED-ADDRESS": 2, "G2-UNLISTED-DESTINATION": 0},
				Replies403:    new(int64(1)), SetAuthority: "g2-setauthorities", ControlTerm: "g2-controlterms"}
			if g.WitnessSource != want.WitnessSource || g.ExecutorImage != want.ExecutorImage || g.UAListSHA256 != want.UAListSHA256 ||
				!maps.Equal(g.GuardLines, want.GuardLines) || g.Replies403 == nil || *g.Replies403 != *want.Replies403 || g.SetAuthority != want.SetAuthority || g.ControlTerm != want.ControlTerm {
				t.Errorf("Record() = %+v\nwant %+v", *g, want)
			}
			if len(kept) != 2 || kept[0].ID != "g2-setauthorities" || kept[0].Kind != "api-snapshot" || kept[1].ID != "g2-controlterms" {
				t.Errorf("files %+v, want the two api-snapshot files", kept)
			}
			if _, err := os.Stat(filepath.Join(call, string(kept[1].Path))); err != nil {
				t.Errorf("%s not copied: %v", kept[1].Path, err)
			}
		})
	}
}
