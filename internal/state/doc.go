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

// Package state keeps the node's state database, state.db, a bbolt file.
//
// Every value is an envelope (envelope.go) whose crc32c covers the bucket
// path, the key and the stored bytes. The buckets:
//
//	meta                    schema, dbID, productUUID, counts, writerMaxSchema
//	markers                 the databases archived before this one
//	boots                   the boots the node has seen
//	claims.granted          by UID key, as claims.revoked and claims.retired
//	rec/<realm>.<localIP>   a record: gen, and the buckets below
//	  blocks, intents, attempts, abandoned, wid, epochs, events, sync, files
//	  claimepochs           by UID key and epoch ID: a claim's epochs
//	archive/<incarnation>/<record>
//	                        a transferred record, as it was under rec
//
// meta/schema numbers this layout. A binary creates TargetSchema, reads
// SupportedSchemas, and Migrate brings an older schema to the target in
// the first write of a start. The verification before it refuses a
// schema the binary does not read as Unreadable and writes nothing, so a
// binary from before a schema never takes its buckets for corruption.
// Schema 2 gave every epoch protocol 1 and confirmed those of Serving
// blocks; schema 3 added the claimepochs bucket.
package state

import "time"

// SocketName is the abstract socket a dra-voip-node binds in the host
// network namespace, whatever paths it mounts.
const SocketName = "@dra-voip-node"

// LockPath is the lock file. It is never renamed or removed, so its flock
// stays on the path while state.db is swapped for another file.
const LockPath = "/var/lib/dra-voip/lock"

// OpenTimeout bounds the wait for bbolt's flock on state.db. bbolt waits
// forever when it is 0.
const OpenTimeout = time.Second
