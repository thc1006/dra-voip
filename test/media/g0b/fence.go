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

package g0b

import (
	"context"
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// Destroy fences lab worker vm with virsh destroy, which stops its QEMU at
// once, and returns when the command started and ended on the lab host's
// clock. Any other VM is refused.
func Destroy(ctx context.Context, d Deps, vm string) (start, end time.Time, err error) {
	v, err := d.Lab.VM(vm)
	if err == nil && v.Role != lab.RoleWorker {
		err = fmt.Errorf("%s is not a worker", vm)
	}
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	start = d.Now()
	_, err = d.host(ctx, "env", "LC_ALL=C", "virsh", "-c", "qemu:///system", "destroy", lab.DomainName(vm))
	return start, d.Now(), err
}
