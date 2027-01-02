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
	PrepareReadback            = "prepare/readback" // before the compare of what it read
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
	ReconcileRow5Files         = "reconcile/row5-files" // before the files of a grant
	WIDAfterChunkReseal        = "wid/after-chunk-reseal"
	CreateAfterOpen            = "create/after-open"
	CreateBeforeRename         = "create/before-rename"
	FilesAfterTmpFsync         = "files/after-tmp-fsync"
	// After the rename, before the directory sync that makes it durable.
	FilesAfterRename   = "files/after-rename"
	FilesAfterDirFsync = "files/after-dir-fsync"
	// Before the node registers with the kubelet.
	StartRegisterEarly = "start/register-early"
	// After the claims directory fsync for a config directory made or removed.
	FilesAfterClaimsDirFsync = "files/after-claims-dir-fsync"
	// Removal of a writer's files of an abandoned intent; an error fails it.
	FilesDeleteOwnAfterAbandon = "files/delete-own-after-abandon"
	// The steps of the corruption path, in their order.
	CorruptAfterNewDB         = "corrupt/after-new-db"
	CorruptAfterSwap          = "corrupt/after-swap"
	CorruptAfterArchiveRename = "corrupt/after-archive-rename"
	// An error at either fails a state.db commit; -before skips the commit.
	StoreCommitErrorBefore = "store/commit-error-before"
	StoreCommitErrorAfter  = "store/commit-error-after"
	// Before the gate's journal writes a record, and before it syncs.
	JournalWrite = "journal/write"
	JournalSync  = "journal/sync"
	// Under the gate's lock, once its admission check let a first offer
	// through and before the offer is sent.
	GateOfferAdmitted = "gate/offer-admitted"
	// Once the gate synced the journal's Request record of a first offer,
	// before the offer is sent.
	GateOfferBeforeExchange = "gate/offer-before-exchange"
	// Once the relay decided to drain, before the gate's admission closes.
	DrainBeforeClose = "drain/before-close"
	// Once the gate read and parsed a request, before its deadline starts;
	// an entry here must name a command.
	GateRequestRead = "gate/request-read"
	// Once RTPengine answered a first offer, before the gate settles it.
	GateOfferReplyLost = "gate/offer-reply-lost"
	// Where gate/offer-reply-lost is, for a delay that ends inside the
	// gate's backend deadline.
	GateOfferReplyHeld = "gate/offer-reply-held"
	// Before the gate sends its own delete of a call whose first offer's
	// outcome is unknown.
	GateOwnDeleteHeld = "gate/own-delete-held"
	// Once ConfirmStart's OK came, before the relay starts RTPengine.
	RelayBeforeChild = "relay/before-child"
	// Once a rollback is sent to RTPengine, before the gate reads the
	// reply. The gate's lock is held: only a delay, of one call's.
	GateRollbackReplyHeld = "gate/rollback-reply-held"
	// Once the executor's Apply saved its intent, before it writes the set's htable keys.
	ExecutorApplyBeforeWrite = "executor/apply-before-write"
	// Once Apply read Kamailio back and saved that, before the status.
	ExecutorApplyBeforeAck = "executor/apply-before-ack"
	// Before Fence writes the ControlTerm's fenceAck.
	ExecutorFenceBeforeAck = "executor/fence-before-ack"
	// Once the API server took the fenceAck, as if its reply was lost.
	ExecutorFenceAfterAck = "executor/fence-after-ack"
)

// ErrReorder tells the caller of StartRegisterEarly to register first.
var ErrReorder = errors.New("fault: register before the CDI specs are rebuilt")

// ErrDrop tells the caller of GateOfferReplyLost to drop RTPengine's reply
// and read on, as if it never came.
var ErrDrop = errors.New("fault: reply dropped")

// ErrHold tells the caller of GateOwnDeleteHeld to keep the delete and
// send it once Released reports true.
var ErrHold = errors.New("fault: delete held")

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
	FilesAfterTmpFsync,
	FilesAfterRename,
	FilesAfterDirFsync,
	StartRegisterEarly,
	FilesAfterClaimsDirFsync,
	FilesDeleteOwnAfterAbandon,
	CorruptAfterNewDB,
	CorruptAfterSwap,
	CorruptAfterArchiveRename,
	StoreCommitErrorBefore,
	StoreCommitErrorAfter,
	JournalWrite,
	JournalSync,
	GateOfferAdmitted,
	GateOfferBeforeExchange,
	DrainBeforeClose,
	GateRequestRead,
	GateOfferReplyLost,
	GateOfferReplyHeld,
	GateOwnDeleteHeld,
	RelayBeforeChild,
	GateRollbackReplyHeld,
	ExecutorApplyBeforeWrite,
	ExecutorApplyBeforeAck,
	ExecutorFenceBeforeAck,
	ExecutorFenceAfterAck,
}
