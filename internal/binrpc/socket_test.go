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

package binrpc

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// A fault keeps the connection; a reply to another cookie closes it, and
// the next call dials again: its cookie starts over.
func TestSocket(t *testing.T) {
	cookies := make(chan uint32, 3)
	path, _ := fakeCtl(t, 3, func(cookie uint32, req []Value) []byte {
		cookies <- cookie
		switch req[0].Str {
		case "htable.get":
			return message(fault, cookie, Value{Kind: Int, Int: 500}, Value{Kind: Str, Str: "Key name doesn't exist in htable."})
		case "core.uptime":
			return message(reply, cookie+1)
		}
		return message(reply, cookie, Value{Kind: Int, Int: 1})
	})
	s := &Socket{Path: path}
	if _, err := s.Call(t.Context(), "htable.get", "tok", "token"); !isFault(err) {
		t.Errorf("htable.get: %v, want a fault", err)
	}
	if _, err := s.Call(t.Context(), "core.uptime"); err == nil || isFault(err) || !strings.Contains(err.Error(), "reply to cookie") {
		t.Errorf("core.uptime: %v, want the error of a reply to another cookie, no fault", err)
	}
	vals, err := s.Call(t.Context(), "pv.shvGet", "auth_ready")
	if want := []Value{{Kind: Int, Int: 1}}; err != nil || !reflect.DeepEqual(vals, want) {
		t.Errorf("pv.shvGet: %+v, %v; want %+v", vals, err, want)
	}
	var got []uint32
	for len(cookies) > 0 {
		got = append(got, <-cookies)
	}
	if !slices.Equal(got, []uint32{1, 2, 1}) {
		t.Errorf("cookies %v, want 1 and 2 on the first connection and 1 on the second", got)
	}
}

func isFault(err error) bool {
	_, ok := errors.AsType[*Fault](err)
	return ok
}

func TestSocketDialFails(t *testing.T) {
	s := &Socket{Path: filepath.Join(t.TempDir(), "ctl")}
	if _, err := s.Call(t.Context(), "core.uptime"); !errors.Is(err, syscall.ENOENT) {
		t.Errorf("call without a socket: %v, want ENOENT", err)
	}
}
