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

package executor

import (
	"context"
	"crypto/rand"
)

// incarnation returns the lifecycle token Kamailio holds, or else the one
// the executor will write once it opens Kamailio, under boot, or "" when
// it holds neither, as after a restart.
func (e *Executor) incarnation(ctx context.Context) (string, error) {
	for _, key := range []string{"token", "boot"} {
		v, ok, err := e.get(ctx, "tok", key)
		if err != nil || ok {
			return v.Str, err
		}
	}
	return "", nil
}

// startIncarnation starts r anew for an incarnation of Kamailio whose
// tables start empty: a token never used before, each set to apply again,
// no admission counters, and Kamailio closed until it opens it. Kamailio
// holds the token under boot meanwhile, so that a restart is seen then too.
func (e *Executor) startIncarnation(ctx context.Context, r *Record) error {
	if err := e.closeGate(ctx); err != nil {
		return err
	}
	r.Incarnation, r.Closed, r.Counted = rand.Text(), true, nil
	for id, a := range r.Sets {
		a.Pending = true
		r.Sets[id] = a
	}
	if err := e.Save(*r); err != nil {
		return err
	}
	return e.writeKey(ctx, "tok", "boot", r.Incarnation)
}
