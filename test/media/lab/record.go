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

package lab

// ResidueSummary is the public record of a residue check. Violations are
// fixed codes such as lab-table-present, never names from the host; the
// full Residue, whose notes name other tables and files, stays private,
// and FullSHA256 is the SHA-256 of that file.
type ResidueSummary struct {
	Schema     int      `json:"schema"`
	BuildID    string   `json:"buildID"`
	Violations []string `json:"violations"`
	Notes      int      `json:"notes"`
	FullSHA256 string   `json:"fullSHA256"`
}
