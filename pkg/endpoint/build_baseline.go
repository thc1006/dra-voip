//go:build dravoip_baseline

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

// BuildAuthority is the authority whose blocks the baseline build serves.
const BuildAuthority = AuthorityBaseline

// What the baseline build of voip-controller writes into a relay Pod in
// place of a claim: the block it chose, the UUID of the grant it asks the
// node for, the node, and the gate that the node removes once it has
// granted the block.
const (
	BlockAnnotation = "dra.voip/block"
	GrantAnnotation = "dra.voip/grant"
	NodeLabel       = "dra.voip/baseline-node"
	GrantGate       = "dra.voip/baseline-grant"
)
