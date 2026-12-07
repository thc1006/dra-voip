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

// Package fault injects faults at named points of a test build, one made
// with the dravoip_faults tag. In other builds the points do nothing.
package fault

import "errors"

// Points of the crash tests. Those named before-something, and
// unprepare/revoke-write, come before their step writes anything; every
// other point comes after its step's write is on disk, unless its comment
// says otherwise.
const (
	PrepareAfterIntent         = "prepare/after-intent"
	PrepareAfterWitness        = "prepare/after-witness"
	PrepareAfterBaseRead       = "prepare/after-base-read"
	PrepareAfterCAS            = "prepare/after-cas"
	PrepareCDIWrite            = "prepare/cdi-write"
	PrepareConfigWrite         = "prepare/config-write"
	PrepareReadback            = "prepare/readback"
	PrepareBeforeCommit        = "prepare/before-commit"
	PrepareBeforeReply         = "prepare/before-reply"
	UnprepareRevokeWrite       = "unprepare/revoke-write"
	UnprepareAfterRevoke       = "unprepare/after-revoke"
	UnprepareAfterCDIDelete    = "unprepare/after-cdi-delete"
	UnprepareAfterConfigDelete = "unprepare/after-config-delete"
	AuthorizeAfterIntent       = "authorize/after-intent"
	AuthorizeAfterCAS          = "authorize/after-cas"
	ConfirmBeforeWrite         = "confirm/before-write"
	SyncAfterCAS               = "sync/after-cas"
	HeartbeatAfterCAS          = "heartbeat/after-cas"
	ReconcileRow5Files         = "reconcile/row5-files"
	WIDAfterChunkReseal        = "wid/after-chunk-reseal"
	CreateAfterOpen            = "create/after-open"
	CreateBeforeRename         = "create/before-rename"
	// Before the node registers with the kubelet.
	StartRegisterEarly = "start/register-early"
	// After the fsync of the claims directory that made the creation or
	// removal of a config directory durable.
	FilesAfterClaimsDirFsync = "files/after-claims-dir-fsync"
	// At the removal of the files a writer wrote for an intent that was
	// abandoned meanwhile; an error there stands for a failed removal.
	FilesDeleteOwnAfterAbandon = "files/delete-own-after-abandon"
)

// ErrReorder is what StartRegisterEarly returns when faults.json reorders
// the start: the caller then registers before it rebuilds the CDI specs.
// No other point can return it.
var ErrReorder = errors.New("fault: register before the CDI specs are rebuilt")

// all lists every point, so that faults.json cannot name one that is not
// in the code.
var all = []string{
	PrepareAfterIntent,
	PrepareAfterWitness,
	PrepareAfterBaseRead,
	PrepareAfterCAS,
	PrepareCDIWrite,
	PrepareConfigWrite,
	PrepareReadback,
	PrepareBeforeCommit,
	PrepareBeforeReply,
	UnprepareRevokeWrite,
	UnprepareAfterRevoke,
	UnprepareAfterCDIDelete,
	UnprepareAfterConfigDelete,
	AuthorizeAfterIntent,
	AuthorizeAfterCAS,
	ConfirmBeforeWrite,
	SyncAfterCAS,
	HeartbeatAfterCAS,
	ReconcileRow5Files,
	WIDAfterChunkReseal,
	CreateAfterOpen,
	CreateBeforeRename,
	StartRegisterEarly,
	FilesAfterClaimsDirFsync,
	FilesDeleteOwnAfterAbandon,
}
