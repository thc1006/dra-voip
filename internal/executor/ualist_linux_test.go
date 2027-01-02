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
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
)

// uaReloads counts the reloads of the UA list among ctl's calls.
func uaReloads(ctl *fakeCtl) int {
	return strings.Count(strings.Join(ctl.calls, "\n"), "permissions.addressReload")
}

// uaLister is applier with a UA list file, and a function that writes it.
func uaLister(t *testing.T) (*Executor, *fakeCtl, *fakeAPI, func(string)) {
	t.Helper()
	e, ctl, api := applier(t)
	e.UAList = filepath.Join(t.TempDir(), "ua.list")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(e.UAList, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("1 192.0.2.1 32 5060\n")
	return e, ctl, api, write
}

// The executor has Kamailio load the list 5 s after its own start, after a
// change of the file and in a new incarnation, and never twice within 5 s.
func TestReloadUAs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api, write := uaLister(t)
		tick := func(when string, d time.Duration, want int) {
			t.Helper()
			time.Sleep(d)
			_ = e.reconcile(t.Context())
			if n := uaReloads(ctl); n != want {
				t.Fatalf("%s: %d reloads, want %d", when, n, want)
			}
		}
		tick("at the start", 0, 0)
		tick("5 s after the start", uaRetry, 1)
		tick("unchanged", time.Minute, 1)
		write("1 192.0.2.2 32 5060\n")
		tick("changed", 0, 2)
		write("1 192.0.2.3 32 5060\n")
		tick("changed again, 4 s later", 4*time.Second, 2)
		tick("changed again, 5 s later", time.Second, 3)
		// Kamailio restarts.
		clear(ctl.tables["tok"])
		_ = e.reconcile(t.Context())
		tick("in a new incarnation", 5*time.Second, 4)
		if want := fmt.Sprintf("%x", sha256.Sum256([]byte("1 192.0.2.3 32 5060\n"))); !strings.Contains(api.noted[len(api.noted)-1], want) {
			t.Errorf("last event %q, want the list's SHA-256 %s", api.noted[len(api.noted)-1], want)
		}
		loaded := slices.DeleteFunc(slices.Clone(api.notes), func(r string) bool { return r != "UAListLoaded" })
		if len(loaded) != 4 || slices.Contains(api.warnings, "UAListNotLoaded") {
			t.Errorf("events %q, warnings %q; want 4 of UAListLoaded and no UAListNotLoaded", api.notes, api.warnings)
		}
	})
}

// A list that Kamailio refuses gives one Warning, another when it comes back
// after the old list, and an error each tick, and is tried again every 5 s.
// After a reload without a reply, or one too soon after another, Kamailio may
// have either list, so the executor reloads even the one it had.
func TestReloadUAsFails(t *testing.T) {
	const method = "permissions.addressReload"
	refused := &binrpc.Fault{Code: 500, Message: "Reload failed."}
	ongoing := &binrpc.Fault{Code: 500, Message: "ongoing reload"}
	for name, tc := range map[string]struct {
		err      error
		warnings int
		back     int // the reloads after the old list is back
	}{
		"refused":        {err: refused, warnings: 1, back: 3},
		"ongoing reload": {err: ongoing, back: 4},
		"no reply":       {err: errors.New("ctl: i/o timeout"), back: 4},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e, ctl, api, write := uaLister(t)
				if _, err := e.incarnation(t.Context()); err != nil {
					t.Fatal(err)
				}
				e.uas.tried = time.Now().Add(-uaRetry)
				if err := e.ReloadUAs(t.Context()); err != nil {
					t.Fatal(err)
				}
				time.Sleep(uaRetry)
				ctl.fail[method] = tc.err
				write("1\n")
				for i := range 6 {
					if err := e.ReloadUAs(t.Context()); !errors.Is(err, tc.err) {
						t.Errorf("%d s after the change: %v, want %v", i, err, tc.err)
					}
					time.Sleep(time.Second)
				}
				if n := uaReloads(ctl); n != 3 || len(api.warnings) != tc.warnings {
					t.Errorf("%d reloads, warnings %q; want 3 and %d", n, api.warnings, tc.warnings)
				}
				time.Sleep(uaRetry)
				delete(ctl.fail, method)
				write("1 192.0.2.1 32 5060\n")
				if err := e.ReloadUAs(t.Context()); err != nil || uaReloads(ctl) != tc.back {
					t.Errorf("the old list again: %v, %d reloads, want %d", err, uaReloads(ctl), tc.back)
				}
				time.Sleep(uaRetry)
				ctl.fail[method] = tc.err
				write("1\n")
				if err := e.ReloadUAs(t.Context()); !errors.Is(err, tc.err) || len(api.warnings) != 2*tc.warnings {
					t.Errorf("the refused list again: %v, warnings %q; want %v and %d", err, api.warnings, tc.err, 2*tc.warnings)
				}
			})
		})
	}
}

// A list that cannot be loaded for a minute, for another reason than a
// refusal, gives one Warning with that reason, and another after the next load.
func TestReloadUAsLate(t *testing.T) {
	const method = "permissions.addressReload"
	for name, tc := range map[string]struct {
		err  error
		file string // what the file's path ends in meanwhile
		want string
	}{
		"ongoing reload": {err: &binrpc.Fault{Code: 500, Message: "ongoing reload"}, want: "ongoing reload"},
		"other code":     {err: &binrpc.Fault{Code: 400, Message: uaRefused}, want: "fault 400"},
		"no reply":       {err: errors.New("ctl: i/o timeout"), want: "i/o timeout"},
		"no file":        {file: ".gone", want: "no such file"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e, ctl, api, _ := uaLister(t)
				list := e.UAList
				e.readInc, e.uas.tried = "tok-1", time.Now().Add(-uaRetry)
				for round := range 2 {
					ctl.fail[method], e.UAList = tc.err, list+tc.file
					for s := range 120 {
						if err := e.ReloadUAs(t.Context()); err == nil {
							t.Fatalf("%d s: no error", s)
						}
						if want := round + s/60; len(api.warnings) != want {
							t.Fatalf("%d s: warnings %q, want %d", s, api.messages, want)
						}
						time.Sleep(time.Second)
					}
					if m := api.messages[round]; api.warnings[round] != "UAListNotLoaded" || !strings.Contains(m, tc.want) || strings.Contains(m, "refused") {
						t.Errorf("Warning %s %q, want UAListNotLoaded with %q and no refusal", api.warnings[round], m, tc.want)
					}
					delete(ctl.fail, method)
					e.UAList = list
					time.Sleep(uaRetry)
					if err := e.ReloadUAs(t.Context()); err != nil {
						t.Fatal(err)
					}
					e.uas.inc = "" // the list has to be loaded again
					time.Sleep(uaRetry)
				}
			})
		})
	}
}

// An Event that could not be created is tried again, without a reload.
func TestReloadUAsEventAgain(t *testing.T) {
	e, ctl, api, _ := uaLister(t)
	e.readInc, e.uas.tried = "tok-1", time.Now().Add(-uaRetry)
	down := errors.New("the API server is down")
	e.kube.Note = func(context.Context, string, string) error { return down }
	if err := e.ReloadUAs(t.Context()); !errors.Is(err, down) {
		t.Errorf("without the API server: %v, want %v", err, down)
	}
	e.kube.Note = api.note
	for range 2 {
		if err := e.ReloadUAs(t.Context()); err != nil {
			t.Error(err)
		}
	}
	if n := uaReloads(ctl); n != 1 || !slices.Equal(api.notes, []string{"UAListLoaded"}) {
		t.Errorf("%d reloads, events %q; want 1 and one UAListLoaded", n, api.notes)
	}
}

// Without a list, its file or an incarnation the executor reloads nothing.
func TestReloadUAsNot(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*Executor)
		ok     bool
	}{
		"no list":        {change: func(e *Executor) { e.UAList = "" }, ok: true},
		"no file":        {change: func(e *Executor) { e.UAList += ".gone" }},
		"no incarnation": {change: func(e *Executor) { e.readInc = "" }, ok: true},
		"ctl down":       {change: func(e *Executor) { e.readErr = errors.New("ctl: refused") }, ok: true},
	} {
		e, ctl, _, _ := uaLister(t)
		e.readInc, e.uas.tried = "tok-1", time.Now().Add(-uaRetry)
		tc.change(e)
		if err := e.ReloadUAs(t.Context()); (err == nil) != tc.ok || uaReloads(ctl) != 0 {
			t.Errorf("%s: %v after %d reloads, want ok %t and none", name, err, uaReloads(ctl), tc.ok)
		}
	}
}
