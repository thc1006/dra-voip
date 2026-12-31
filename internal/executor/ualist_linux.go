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
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
)

// uaRetry is the least time that Kamailio wants between two reloads.
const uaRetry = 5 * time.Second

// uaRefused is the fault of a reload whose list Kamailio refuses.
const uaRefused = "Reload failed."

// uaList is what the executor knows of the UA list in Kamailio.
type uaList struct {
	inc, loaded string    // the last incarnation that reloaded it, and its content then
	noted       bool      // whether an Event told of that
	tried       time.Time // the last reload
	err         error     // of that reload
	warned      string    // the content that the last Warning was about
}

// ReloadUAs has Kamailio load the file UAList again when this incarnation
// has not loaded its content yet. Kamailio keeps the list it had when it
// refuses the file: a Warning Event says so, once for each change to such a
// file, and the reload is tried again.
func (e *Executor) ReloadUAs(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.UAList == "" || e.readErr != nil || e.readInc == "" {
		return nil
	}
	b, err := os.ReadFile(e.UAList)
	if err != nil {
		return fmt.Errorf("UA list: %w", err)
	}
	list := string(b)
	if e.uas.inc == e.readInc && e.uas.loaded == list {
		e.uas.warned = ""
		return e.noteUAs(ctx)
	}
	if e.uas.tried.IsZero() {
		e.uas.tried = time.Now() // the executor before this one may have reloaded just now
	}
	if time.Since(e.uas.tried) < uaRetry {
		return e.uas.err
	}
	_, err = e.ctl.Call(ctx, "permissions.addressReload")
	e.uas.tried, e.uas.err = time.Now(), nil
	if err == nil {
		e.uas.inc, e.uas.loaded, e.uas.warned, e.uas.noted = e.readInc, list, "", false
		return e.noteUAs(ctx)
	}
	e.uas.err = fmt.Errorf("UA list not loaded: %w", err)
	if f, ok := errors.AsType[*binrpc.Fault](err); !ok || f.Code != 500 || f.Message != uaRefused {
		// The reply is lost or another reload came first: Kamailio may have either list.
		e.uas.inc = ""
		return e.uas.err
	}
	if e.uas.warned == list {
		return e.uas.err
	}
	if werr := e.kube.Warn(ctx, "UAListNotLoaded", fmt.Sprintf("Kamailio refused the UA list with SHA-256 %x and keeps the one it had, "+
		"so an address removed since still counts; it will not start again with the refused list: %v", sha256.Sum256(b), err)); werr != nil {
		return errors.Join(e.uas.err, werr)
	}
	e.uas.warned = list
	return e.uas.err
}

// noteUAs creates the Event of the last reload, unless it did.
func (e *Executor) noteUAs(ctx context.Context) error {
	if e.uas.noted {
		return nil
	}
	err := e.kube.Note(ctx, "UAListLoaded", fmt.Sprintf("Kamailio loaded the UA list with SHA-256 %x", sha256.Sum256([]byte(e.uas.loaded))))
	e.uas.noted = err == nil
	return err
}
