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

package endpoint

// UndecidedError rejects input whose handling is still an open question,
// named by ID, until that question is answered. Field names the input.
type UndecidedError struct {
	ID    string
	Field string
}

func (e *UndecidedError) Error() string {
	if e.Field == "" {
		return "undecided/" + e.ID
	}
	return "undecided/" + e.ID + ": " + e.Field
}
