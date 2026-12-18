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

// Command ctevents prints the NEW and DESTROY events of the conntrack
// table of its network namespace, one line each, until it is stopped.
package main

import (
	"fmt"
	"os"
)

func main() {
	if err := listen(os.Stdout); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "ctevents: %v\n", err)
		os.Exit(1)
	}
}
