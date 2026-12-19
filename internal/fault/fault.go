//go:build !dravoip_faults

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

package fault

// SetDir does nothing without the dravoip_faults tag.
func SetDir(string) {}

// Point does nothing without the dravoip_faults tag.
func Point(string) error { return nil }

// PointCall does nothing without the dravoip_faults tag.
func PointCall(string, string, string) error { return nil }

// PointData does nothing without the dravoip_faults tag. With it, a
// corrupt fault writes to data, so data must be the caller's own copy,
// never a bbolt value or other read-only memory.
func PointData(string, []byte) error { return nil }

// Released reports true without the dravoip_faults tag: nothing is held.
func Released(string) bool { return true }
