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

package files

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/state"
)

// FillDeps is what Fill writes with. Files and Commit run local
// transactions under the context they are given.
type FillDeps struct {
	UIDLock              *locks.Lock
	Claims, Journal, CDI string // ClaimsDir, JournalDir and CDIDir outside tests
	RelayUID             int
	Events               *events.Recorder
	// Files returns the stored bytes to write, or false when none may be.
	Files func(ctx context.Context) (state.GrantFiles, bool, error)
	// Commit commits with the files read back; false if Files was too late.
	Commit func(ctx context.Context, readBack state.GrantFiles) (bool, error)
}

// Fill writes uid's directories and grant files from the stored bytes
// under uid's per-UID lock, then commits the grant (decision 21). It
// reports whether it committed. If the intent was abandoned meanwhile,
// it removes the two files it wrote. It records how long it waited for
// the lock and held it.
func Fill(ctx context.Context, uid string, d FillDeps) (bool, error) {
	start := time.Now()
	ctx, release, err := locks.Acquire(ctx, locks.PerUID, d.UIDLock, locks.PerUIDWait)
	if err != nil {
		return false, fmt.Errorf("per-UID lock of %s: %w", uid, err)
	}
	got := time.Now()
	defer func() {
		release()
		_ = d.Events.Record("uid-lock", map[string]any{"claim": uid, "waitNs": got.Sub(start), "heldNs": time.Since(got)})
	}()
	stored, ok, err := d.Files(ctx)
	if err != nil || !ok {
		return false, err
	}
	config, err := MakeConfigDir(d.Claims, uid)
	if err != nil {
		return false, err
	}
	if _, err := MakeJournalDir(d.Journal, uid, d.RelayUID); err != nil {
		return false, err
	}
	var back state.GrantFiles
	if back.Endpoint, err = WriteFile(d.Events, config, EndpointName, EndpointName, stored.Endpoint, EndpointMode); err != nil {
		return false, err
	}
	if err := fault.Point(fault.PrepareConfigWrite); err != nil {
		return false, err
	}
	if _, err := WriteFile(d.Events, d.CDI, CDIFileName(uid), CDITempPrefix(uid), stored.CDI, CDIMode); err != nil {
		return false, err
	}
	if err := fault.Point(fault.PrepareCDIWrite); err != nil {
		return false, err
	}
	if back.CDI, err = ReadBackCDI(filepath.Join(d.CDI, CDIFileName(uid)), stored.CDI); err != nil {
		return false, err
	}
	if err := fault.Point(fault.PrepareBeforeCommit); err != nil {
		return false, err
	}
	committed, err := d.Commit(ctx, back)
	if err != nil || committed {
		return committed, err
	}
	// An Unprepare cleans up what this leaves, in the same per-UID lock.
	if err := fault.Point(fault.FilesDeleteOwnAfterAbandon); err != nil {
		return false, err
	}
	return false, errors.Join(RemoveFile(d.CDI, CDIFileName(uid)), RemoveFile(config, EndpointName))
}
