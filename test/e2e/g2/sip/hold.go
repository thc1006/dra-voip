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

package sip

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// ReadM06Hold judges M06's variant hold as ReadM13 does M13.
func ReadM06Hold(dir, sha, env string) ([]g1.Observation, []string, error) {
	r, err := ReadRun(dir, sha, env)
	if err != nil {
		return nil, nil, err
	}
	obs, notes := M06Hold(readHold(dir, r))
	return obs, notes, nil
}

// readHold adds to r, the held call of M06 in dir, the second call and
// what is known of Kamailio's table of entries.
func readHold(dir string, r Run) M06HoldRun {
	h := M06HoldRun{Run: r}
	e := evidence{dir, map[string]string{}}
	e.read("kamailio-pods.json", func(path string) error {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var pods corev1.PodList
		if err := json.Unmarshal(b, &pods); err != nil {
			return err
		}
		if len(pods.Items) != 1 {
			return fmt.Errorf("%d Pods of Kamailio, want one", len(pods.Items))
		}
		for _, c := range pods.Items[0].Spec.Containers {
			if c.Name == "kamailio" {
				h.Args = c.Args
			}
		}
		if !slices.ContainsFunc(pods.Items[0].Status.ContainerStatuses, func(s corev1.ContainerStatus) bool { return s.Name == "kamailio" && s.RestartCount == 0 }) {
			return errors.New("does not show that Kamailio did not restart, which empties its table")
		}
		return nil
	})
	for i, name := range []string{"total-before.txt", "total-after.txt"} {
		e.read(name, func(path string) error {
			b, err := os.ReadFile(path)
			if err == nil {
				h.Totals[i], err = strconv.Atoi(strings.TrimSpace(string(b)))
			}
			return err
		})
	}
	second := readCall(filepath.Join(dir, "second"))
	h.Second = second.ID
	for _, why := range second.Unread {
		h.SceneUnread = append(h.SceneUnread, "second/"+why)
	}
	for name, why := range e.unread {
		h.SceneUnread = append(h.SceneUnread, name+": "+why)
	}
	slices.Sort(h.SceneUnread)
	return h
}
