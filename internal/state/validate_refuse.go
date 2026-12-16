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

import (
	"fmt"
	"slices"
)

// Refusal is the message of a node that refuses to start on r: the
// verdict and its evidence, the stored schemas, those this binary reads,
// and the way out. The node writes it to its termination message, an
// Event and its log, and exits with r.Verdict.ExitCode().
func (r Report) Refusal() string {
	way := "run `dra-voip-node state archive-unreadable` with the image the node is to run"
	switch {
	case r.Verdict == Unreadable && r.Schema == 0:
		// The file format or an envelope is newer than this binary.
		way = "go back to the release that wrote the file, or " + way
	case r.Verdict == Unreadable && r.Schema > MaxSupportedSchema():
		// A newer release wrote it, as after a rollback past its schema.
		way = fmt.Sprintf("upgrade to a release that reads schema %d", r.Schema)
	case r.Verdict == Unreadable && (!slices.Contains(SupportedSchemas, r.Schema) || skipsTransition(r.Schema, r.WriterMaxSchema)):
		way = "helm rollback first, then install the transitional release"
	}
	return fmt.Sprintf("state database %v: %s; stored schema %d, writer max schema %d; this binary reads schemas %v; %s",
		r.Verdict, r.Evidence, r.Schema, r.WriterMaxSchema, SupportedSchemas, way)
}

// RefusalError is a start that refuses the state database at Path on
// Report. Its message is the report's Refusal, and dra-voip-node exits
// with the verdict's ExitCode.
type RefusalError struct {
	Path   string
	Report Report
}

func (e *RefusalError) Error() string { return e.Path + ": " + e.Report.Refusal() }
