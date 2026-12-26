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

// Package containertest removes the containers of tests.
package containertest

import (
	"context"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// Remove removes a container at the end of t. If t failed, it prints the
// container's log first, which goes with the container.
func Remove(t testing.TB, rt *containers.Runtime, name string) {
	t.Helper()
	if t.Failed() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		log, err := rt.Logs(ctx, name)
		t.Logf("log of %s (error: %v):\n%s", name, err, log)
	}
	if err := rt.Remove(context.Background(), name); err != nil {
		t.Error(err)
	}
}

// RemoveEarly removes a container in the middle of t. If t has failed by its
// end, it prints the log the container had here.
func RemoveEarly(t testing.TB, rt *containers.Runtime, name string) {
	t.Helper()
	var err error
	log, ok := rt.Followed(name)
	if !ok {
		log, err = rt.Logs(t.Context(), name)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("log of %s, removed during the test (error: %v):\n%s", name, err, log)
		}
	})
	if err := rt.Remove(t.Context(), name); err != nil {
		t.Fatal(err)
	}
}
