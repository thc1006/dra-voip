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

package g1

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// WatchEvent is an event of a watch, its type ADDED, MODIFIED or DELETED.
type WatchEvent[T any] struct {
	Type   string
	Object T
}

// Watched returns the objects of the events that kubectl get --watch
// --output-watch-events -o json wrote to file, in their order.
func Watched[T any](file string) ([]T, error) {
	events, err := WatchEvents[T](file)
	var out []T
	for _, e := range events {
		out = append(out, e.Object)
	}
	return out, err
}

// WatchEvents is Watched with each event's type.
func WatchEvents[T any](file string) ([]WatchEvent[T], error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []WatchEvent[T]
	for d := json.NewDecoder(f); ; {
		var e WatchEvent[T]
		if err := d.Decode(&e); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return out, fmt.Errorf("%s: %w", file, err)
		}
		out = append(out, e)
	}
}

// watchBroke voids c when the watch of what broke, or saw nothing.
func watchBroke[T any, P interface {
	*T
	GetResourceVersion() string
}](c *check, what string, seen []T, whole bool) {
	switch {
	case len(seen) == 0:
		c.voidf("observation-requirement", "the watch of %s saw no version, whole %t", what, whole)
	case !whole:
		c.voidf("observation-requirement", "the watch of %s broke after %d versions, the last at resourceVersion %s",
			what, len(seen), P(&seen[len(seen)-1]).GetResourceVersion())
	}
}
