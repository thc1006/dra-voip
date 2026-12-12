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
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
)

// closedSets returns those of sets that are closed: not candidates, with
// an end count equal to the begin count read after it. The route counts a
// begin before it checks that the set is a candidate, so no admission is
// then in flight on such a set and none can pass the check, and one walk
// of the dialogs after this counts the set exactly. A set whose counts
// differ is read again, at most three times. fault says that admfault is
// not 0 or did not read: Kamailio failed to count an admission.
func (e *Executor) closedSets(ctx context.Context, sets []int32) (closed []int32, fault bool, err error) {
	cand, err := e.dump(ctx, "cand")
	if err != nil {
		return nil, false, err
	}
	var open []int32
	for _, s := range sets {
		// As the route reads it: a missing key is no candidate either.
		if f := strings.Split(cand[strconv.Itoa(int(s))].Str, ":"); len(f) < 2 || f[1] != "1" {
			open = append(open, s)
		}
	}
	for try := 0; ; try++ {
		end, err := e.dump(ctx, "adme")
		if err != nil {
			return nil, false, err
		}
		begin, err := e.dump(ctx, "admb")
		if err != nil {
			return nil, false, err
		}
		if try == 0 {
			v, err := e.shv(ctx, "admfault")
			fault = err != nil || v != 0
		}
		open = slices.DeleteFunc(open, func(s int32) bool {
			// A key not in the table is the zero Value, the int 0. The
			// counts are the low 32 bits of Kamailio's, which are equal
			// only if the full counts are while fewer than 2^32
			// admissions are in flight.
			k := strconv.Itoa(int(s))
			if end[k].Kind != binrpc.Int || begin[k].Kind != binrpc.Int || end[k].Int != begin[k].Int {
				return false
			}
			closed = append(closed, s)
			return true
		})
		if len(open) == 0 || try == 3 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	slices.Sort(closed)
	return closed, fault, nil
}

// dump reads table whole, one slot at a time: the value of each key.
func (e *Executor) dump(ctx context.Context, table string) (map[string]binrpc.Value, error) {
	slots, err := e.ctl.Call(ctx, "htable.dump", table)
	if err != nil {
		return nil, err
	}
	keys := map[string]binrpc.Value{}
	for _, s := range slots {
		for _, item := range member(s, "slot").Members {
			name, v := member(item, "name"), member(item, "value")
			if name.Kind != binrpc.Str || v.Name != "value" {
				return nil, fmt.Errorf("htable.dump %s: an item without its name or value: %+v", table, item)
			}
			keys[name.Str] = v
		}
	}
	return keys, nil
}
