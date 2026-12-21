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

package gatefault

import "github.com/thc1006/dra-voip/test/e2e/g1"

// Judges judge a gate fault case, by its ID, or a variant, by case/variant,
// from the files its run left in a directory. A case whose text says "As"
// another is judged from that case's run, by its judge.
var Judges = map[string]func(dir string) ([]g1.Observation, error){
	"M10":  M10,
	"M11":  M11,
	"M16":  M16,
	"M17":  M17, // the replaced variant
	"NG05": NG05,
	"NG09": M10,
	"NG10": M16,

	"M17/before-child": M17BeforeChild,
}
