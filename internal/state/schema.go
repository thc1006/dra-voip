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

// schemas fixes, for each schema, the keys of meta and the payload
// versions of each kind.
var schemas = map[uint32]struct {
	metaKeys []string
	versions func(Kind) []uint16
}{
	1: {[]string{"counts", "dbID", "productUUID", "schema", "writerMaxSchema"}, func(Kind) []uint16 { return []uint16{1} }},
}

// versionAllowed reports whether a supported schema allows payload version
// v of kind k. With one schema that is the database's own.
func versionAllowed(k Kind, v uint16) bool {
	for _, s := range SupportedSchemas {
		if slices.Contains(schemas[s].versions(k), v) {
			return true
		}
	}
	return false
}
