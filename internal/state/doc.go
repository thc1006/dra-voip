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

// Package state keeps the node's state database.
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
