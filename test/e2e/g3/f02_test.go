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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// t0 is when the control's freeze began; the cut runs from 10 to 20
// minutes after it.
var t0 = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// got is o as a watch got it at d after t0.
func got[T any](d time.Duration, o T) Seen[T] {
	return Seen[T]{At: t0.Add(d), Type: "MODIFIED", Object: o}
}

// seenFile is versions as a driver writes a watch file.
func seenFile[T any](t *testing.T, versions []Seen[T]) []byte {
	t.Helper()
	var b []byte
	for _, v := range versions {
		l, err := json.Marshal(map[string]any{"type": v.Type, "object": v.Object})
		if err != nil {
			t.Fatal(err)
		}
		b = fmt.Appendf(b, "%s %s\n", v.At.Format(time.RFC3339Nano), l)
	}
	return b
}

func TestSeen(t *testing.T) {
	pod := func(rv string) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", UID: "u", ResourceVersion: rv}}
	}
	other := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "q", UID: "v", ResourceVersion: "3"}}
	for _, tt := range []struct {
		name string
		file string
		ok   bool
	}{
		{name: "in order", file: string(seenFile(t, []Seen[corev1.Pod]{got(0, pod("5")), got(0, other), got(time.Second, pod("7"))})), ok: true},
		{name: "an older version later", file: string(seenFile(t, []Seen[corev1.Pod]{got(0, pod("7")), got(time.Second, pod("5"))}))},
		{name: "no time", file: `{"type":"ADDED","object":{"metadata":{"name":"p"}}}` + "\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "w.json")
			if err := os.WriteFile(f, []byte(tt.file), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := seen[corev1.Pod](f)
			if (err == nil) != tt.ok {
				t.Fatalf("seen() = %d versions, %v; want ok %t", len(got), err, tt.ok)
			}
			if tt.ok && (len(got) != 3 || got[2].At != t0.Add(time.Second) || got[2].Object.ResourceVersion != "7") {
				t.Errorf("seen() = %+v, want three versions, the last 7 at %s", got, t0.Add(time.Second))
			}
		})
	}
}
