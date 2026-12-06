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
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// SystemURI is the only libvirt URI labctl takes: the lab table and image
// directory are handled on this host.
const SystemURI = "qemu:///system"

// Env is how labctl reaches the lab host. SSH uses the keys of the build
// at hand.
type Env struct {
	Exec                       lab.Exec
	Start                      lab.Starter
	Now                        func() time.Time
	Sleep                      func(context.Context, time.Duration) error
	Lab                        lab.Lab
	StateDir, EvidenceDir, URI string
	SSH                        lab.SSH
	Log                        io.Writer
}

// virsh runs virsh on e.URI in the C locale.
func (e Env) virsh(ctx context.Context, args ...string) ([]byte, error) {
	if e.URI != SystemURI {
		return nil, fmt.Errorf("libvirt URI %q is not %s", e.URI, SystemURI)
	}
	out, _, err := e.Exec(ctx, append([]string{"env", "LC_ALL=C", "virsh", "-c", e.URI}, args...), nil)
	if err != nil {
		return nil, fmt.Errorf("virsh %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// virshList returns the names virsh prints one per line.
func (e Env) virshList(ctx context.Context, args ...string) ([]string, error) {
	out, err := e.virsh(ctx, args...)
	if err != nil {
		return nil, err
	}
	var names []string
	for l := range strings.Lines(string(out)) {
		if l = strings.TrimSuffix(l, "\n"); l != "" {
			names = append(names, l)
		}
	}
	return names, nil
}

// Found is what Discover found of the lab on the host. Unknown holds each
// query that failed or printed what it could not read: a resource that may
// be there.
type Found struct {
	Domains []FoundDomain
	Unknown []string
	// others are the domains without the lab prefix.
	others []string
}

// FoundDomain is a domain with a lab name and the lab UUID of that name.
type FoundDomain struct {
	Name, UUID, State  string
	Active, Persistent bool
	Meta               lab.LabMeta
	MetaErr            string
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// discoverDomains adds the lab's domains to f. A lab name that is no VM of
// e.Lab or that has another UUID is an error: the name is reserved for the
// lab, and a domain under it is not the lab's to remove or to keep. The
// build in each domain's metadata is recorded, not judged. Domains of
// other names are only listed.
func discoverDomains(ctx context.Context, e Env, f *Found) error {
	all, err := e.virshList(ctx, "list", "--all", "--name")
	if err != nil {
		return err
	}
	active, err := e.virshList(ctx, "list", "--name")
	if err != nil {
		return err
	}
	transient, err := e.virshList(ctx, "list", "--all", "--transient", "--name")
	if err != nil {
		return err
	}
	var refuse []error
	byVM := map[string]FoundDomain{}
	for _, name := range all {
		vm, isLab := strings.CutPrefix(name, lab.DomainPrefix)
		if !isLab {
			f.others = append(f.others, name)
			continue
		}
		if _, err := e.Lab.VM(vm); err != nil {
			refuse = append(refuse, fmt.Errorf("domain %s has the lab prefix, but %s is no lab VM", name, vm))
			continue
		}
		want, err := lab.VMUUID(vm)
		if err != nil {
			return err
		}
		d := FoundDomain{Name: name, Active: slices.Contains(active, name), Persistent: !slices.Contains(transient, name)}
		out, err := e.virsh(ctx, "domuuid", name)
		if err != nil {
			f.Unknown = append(f.Unknown, err.Error())
			continue
		}
		if d.UUID = strings.TrimSpace(string(out)); !uuidRE.MatchString(d.UUID) {
			f.Unknown = append(f.Unknown, fmt.Sprintf("virsh domuuid %s printed %q", name, out))
			continue
		}
		if d.UUID != want {
			refuse = append(refuse, fmt.Errorf("domain %s has UUID %s, not the lab's %s", name, d.UUID, want))
			continue
		}
		if out, err = e.virsh(ctx, "domstate", name); err != nil {
			f.Unknown = append(f.Unknown, err.Error())
			continue
		}
		d.State = strings.TrimSpace(string(out))
		if out, err = e.virsh(ctx, "dumpxml", name); err != nil {
			f.Unknown = append(f.Unknown, err.Error())
			continue
		}
		// Metadata that is not the lab's is recorded for Classify; XML
		// that cannot be read leaves the domain unknown.
		d.Meta, err = lab.ParseLabMetadata(out)
		if notLab, ok := errors.AsType[*lab.NotLabError](err); ok {
			d.MetaErr = notLab.Reason
		} else if err != nil {
			f.Unknown = append(f.Unknown, fmt.Sprintf("virsh dumpxml %s: %v", name, err))
			continue
		}
		byVM[vm] = d
	}
	// A lab domain must be in the full list; one only in the others may
	// have come or gone in between.
	for _, name := range slices.Concat(active, transient) {
		if strings.HasPrefix(name, lab.DomainPrefix) && !slices.Contains(all, name) {
			f.Unknown = append(f.Unknown, fmt.Sprintf("domain %s is active or transient but not in virsh list --all", name))
		}
	}
	for _, vm := range e.Lab.Names() {
		if d, ok := byVM[vm]; ok {
			f.Domains = append(f.Domains, d)
		}
	}
	return errors.Join(refuse...)
}
