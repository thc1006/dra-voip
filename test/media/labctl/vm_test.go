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

package labctl

import (
	"errors"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestOnVM(t *testing.T) {
	h := newVMHost(t)
	arg := "--outbound=sip:10.77.0.10;lr *"
	h.run["ua-1 echo "+arg] = "ok\n"
	h.vmFail["cp false"] = &lab.ExitError{Code: 1}
	e := h.env()
	ua1, _ := e.Lab.VM("ua-1")
	if out, err := e.onVM(t.Context(), ua1, "echo", arg); err != nil || string(out) != "ok\n" {
		t.Errorf("onVM = %q, %v", out, err)
	}
	cp, _ := e.Lab.VM("cp")
	_, err := e.onVM(t.Context(), cp, "false")
	if _, ok := errors.AsType[*lab.ExitError](err); !ok || !strings.HasPrefix(err.Error(), "cp: false: ") {
		t.Errorf("err = %v, want the VM, the command and the exit", err)
	}
}
