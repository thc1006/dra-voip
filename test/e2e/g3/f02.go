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
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Seen is a version of an object that a watch got at At, by an event of
// Type ADDED, MODIFIED or DELETED.
type Seen[T any] struct {
	At     time.Time
	Type   string
	Object T
}

// seen reads a watch file of a driver: on each line the time it got the
// event, in RFC 3339, a space, and the event as kubectl get --watch
// --output-watch-events -o json writes it, compact. An object's versions
// must come in the order of their resourceVersions.
func seen[T any](file string) ([]Seen[T], error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []Seen[T]
	last := map[string]uint64{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 16<<20)
	for n := 1; sc.Scan(); n++ {
		at, line, _ := strings.Cut(sc.Text(), " ")
		var e struct {
			Type   string
			Object json.RawMessage
		}
		var meta struct{ Metadata metav1.ObjectMeta }
		var s Seen[T]
		t, err := time.Parse(time.RFC3339Nano, at)
		if err == nil {
			err = json.Unmarshal([]byte(line), &e)
		}
		if err == nil {
			err = errors.Join(json.Unmarshal(e.Object, &s.Object), json.Unmarshal(e.Object, &meta))
		}
		if err != nil {
			return out, fmt.Errorf("%s:%d: %w", file, n, err)
		}
		uid, v := string(meta.Metadata.UID), rv(meta.Metadata.ResourceVersion)
		if v < last[uid] {
			return out, fmt.Errorf("%s:%d: %s came at %s after resourceVersion %d", file, n, meta.Metadata.ResourceVersion, at, last[uid])
		}
		last[uid] = v
		s.At, s.Type = t.UTC(), e.Type
		out = append(out, s)
	}
	return out, sc.Err()
}
