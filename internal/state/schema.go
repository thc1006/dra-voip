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

package state

import "slices"

// TargetSchema is the schema this binary creates and migrates to.
const TargetSchema = 1

// SupportedSchemas are the schemas this binary reads and writes.
var SupportedSchemas = []uint32{1}

// MaxSupportedSchema is what this binary writes to meta/writerMaxSchema.
func MaxSupportedSchema() uint32 { return slices.Max(SupportedSchemas) }

// versionAllowed reports whether schema 1, the only supported one, allows
// payload version v: version 1 for every kind. Its meta keys
// are those of metaKinds.
func versionAllowed(v uint16) bool { return v == payloadV1 }
