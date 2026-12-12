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
	"errors"

	"github.com/thc1006/dra-voip/internal/binrpc"
)

// incarnation returns the lifecycle token of Kamailio's incarnation, the
// value of boot, which the executor never removes. It returns "" for a new
// incarnation: without boot, as after a restart, or with a token that is
// not boot's, as one written as Kamailio restarted.
func (e *Executor) incarnation(ctx context.Context) (string, error) {
	tok, opened, err := e.get(ctx, "tok", "token")
	if err != nil {
		return "", err
	}
	boot, ok, err := e.get(ctx, "tok", "boot")
	if err != nil || !ok || opened && tok.Str != boot.Str {
		return "", err
	}
	return boot.Str, nil
}

// startIncarnation starts r anew for a new incarnation of Kamailio: a
// token never used before, each set to apply again, no admission counters,
// and Kamailio closed until it opens it. Kamailio holds the token under
// boot from now on, and under token once open.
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
	// Fault 404 means there was no token to delete.
	_, err := e.ctl.Call(ctx, "htable.delete", "tok", "token")
	if f, ok := errors.AsType[*binrpc.Fault](err); ok && f.Code == 404 {
		err = nil
	}
	if err != nil {
		return err
	}
	return e.writeKey(ctx, "tok", "boot", r.Incarnation)
}
