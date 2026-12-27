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

package v1alpha1

// AddressPartitionName returns the name of the AddressPartition of realm's ip.
func AddressPartitionName(realm, ip string) string { return realm + "." + ip }

// Has reports whether one range in effect gives ports first to last to record.
func (s AddressPartitionSpec) Has(record string, first, last int64) bool {
	for _, r := range s.Ranges {
		if !r.Retired && r.Record == record && r.First <= first && last <= r.Last {
			return true
		}
	}
	return false
}

// Overlaps reports whether r has one of the ports first to last.
func (r AddressRange) Overlaps(first, last int64) bool { return r.First <= last && first <= r.Last }
