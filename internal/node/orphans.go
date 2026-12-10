//go:build linux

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

package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// archiveOrphans moves each CDI spec and config directory of a claim
// state.db does not know, as after a lost or archived state.db, to a new
// directory under stateDir's archive, which it returns, "" if there were
// none (decision 22). A claim is known while it holds a block, has an
// epoch that has not ended or a grant intent open. A CDI spec is copied
// and then removed: /var/run/cdi is on another file system.
func (n *Node) archiveOrphans(ctx context.Context, stateDir string) (string, error) {
	uids, err := n.claimFiles()
	if err != nil {
		return "", err
	}
	arch := ""
	for _, uid := range uids {
		_, release, err := locks.Acquire(ctx, locks.PerUID, n.uidLock(uid), locks.PerUIDWait)
		if err != nil {
			return arch, fmt.Errorf("%w: per-UID lock of %s: %w", reconcile.ErrRetry, uid, err)
		}
		known, err := n.known(uid)
		if err == nil && !known && arch == "" {
			arch = filepath.Join(stateDir, "archive", fmt.Sprintf("%s-%d", n.BootID, time.Now().UnixNano()))
			err = os.MkdirAll(arch, 0o700)
		}
		if err == nil && !known {
			err = n.moveOrphan(uid, arch)
		}
		release()
		if err != nil {
			return arch, fmt.Errorf("orphan files of %s: %w", uid, err)
		}
	}
	return arch, nil
}

// claimFiles returns the claim UIDs that have a CDI spec or a config
// directory.
func (n *Node) claimFiles() ([]string, error) {
	var uids []string
	for _, dir := range []string{n.CDI, n.Claims} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			uid := e.Name()
			if dir == n.CDI {
				uid = strings.TrimSuffix(strings.TrimPrefix(uid, "dra.voip-claim-"), ".json")
				if files.CDIFileName(uid) != e.Name() {
					continue
				}
			}
			if files.ValidUID(uid) == nil && !slices.Contains(uids, uid) {
				uids = append(uids, uid)
			}
		}
	}
	return uids, nil
}

// known reports whether state.db knows claim uid.
func (n *Node) known(uid string) (bool, error) {
	known := false
	err := n.Ledger.view(func(tx *ledgerTx) error {
		blocks, err := tx.tx.Blocks(n.Record)
		if err != nil {
			return err
		}
		intents, err := tx.Intents()
		if err != nil {
			return err
		}
		epochs, err := tx.tx.ClaimEpochs(n.Record, uid)
		for _, id := range epochs {
			e, _, err := tx.tx.Epoch(n.Record, id)
			if err != nil {
				return err
			}
			known = known || e.End == ""
		}
		known = known || slices.ContainsFunc(blocks, func(b state.NamedBlock) bool { return b.ClaimUID == uid }) ||
			slices.ContainsFunc(intents, func(in reconcile.Intent) bool {
				return in.Kind == reconcile.Grant && !in.Abandoned && in.Body.ClaimUID == uid
			})
		return err
	})
	return known, err
}

// moveOrphan moves uid's CDI spec and config directory into arch.
func (n *Node) moveOrphan(uid, arch string) error {
	name := files.CDIFileName(uid)
	b, err := os.ReadFile(filepath.Join(n.CDI, name))
	switch {
	case err == nil:
		_, err = files.WriteFile(n.Events, arch, name, name, b, 0o600)
		if err == nil {
			err = files.RemoveFile(n.CDI, name)
		}
	case errors.Is(err, fs.ErrNotExist):
		err = nil
	}
	if err != nil {
		return err
	}
	err = os.Rename(filepath.Join(n.Claims, uid), filepath.Join(arch, uid))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
