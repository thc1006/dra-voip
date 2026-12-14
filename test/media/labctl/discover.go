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
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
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
	Domains  []FoundDomain
	Networks []FoundNetwork
	Table    FoundTable
	Files    []FoundFile
	Injector bool
	Unknown  []string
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

// FoundNetwork is a network with a lab name, or with another name on a lab
// bridge. MetaErr is why its metadata is not the lab's.
type FoundNetwork struct {
	Name, UUID, Bridge string
	Active             bool
	Meta               lab.LabMeta
	MetaErr            string
}

// FoundTable is table bridge dravoip_lab: whether it is loaded and the
// SHA-256 of its listing without counters.
type FoundTable struct {
	Present         bool
	StatelessSHA256 string
	// listing is what was hashed, for Classify.
	listing []byte
}

// labTable is the lab table as nft list tables prints it.
const labTable = "table bridge dravoip_lab"

// Discover finds what of the lab is on the host, reading only. It returns
// an error when a lab name is used by something else, once every check
// has run, so that each reason shows at once.
func Discover(ctx context.Context, e Env) (Found, error) {
	var f Found
	err := errors.Join(discoverDomains(ctx, e, &f), discoverNetworks(ctx, e, &f))
	discoverTable(ctx, e, &f)
	err = errors.Join(err, discoverFiles(ctx, e, &f))
	var ierr error
	if f.Injector, ierr = injectorHere(); ierr != nil {
		f.Unknown = append(f.Unknown, ierr.Error())
	}
	if err != nil {
		return Found{}, err
	}
	return f, nil
}

// sudo runs argv as root if the root allowlist has it.
func (e Env) sudo(ctx context.Context, argv ...string) ([]byte, error) {
	c, err := lab.Sudo(lab.SudoCall{Argv: argv}, e.StateDir)
	if err != nil {
		return nil, err
	}
	out, _, err := e.Exec(ctx, c.Argv, c.Stdin)
	if err != nil {
		return nil, fmt.Errorf("sudo %s: %w", strings.Join(argv, " "), err)
	}
	return out, nil
}

type networkXML struct {
	Name   string `xml:"name"`
	UUID   string `xml:"uuid"`
	Bridge struct {
		Name string `xml:"name,attr"`
	} `xml:"bridge"`
}

// discoverNetworks adds the lab networks and any other network on a lab
// bridge. A lab name that is no lab network or that has another bridge is
// an error.
func discoverNetworks(ctx context.Context, e Env, f *Found) error {
	all, err := e.virshList(ctx, "net-list", "--all", "--name")
	if err != nil {
		return err
	}
	active, err := e.virshList(ctx, "net-list", "--name")
	if err != nil {
		return err
	}
	bridges := map[string]string{}
	for _, n := range e.Lab.Networks() {
		bridges[n.Name] = n.Bridge
	}
	var refuse []error
	for _, name := range all {
		out, err := e.virsh(ctx, "net-dumpxml", name)
		if err != nil {
			f.Unknown = append(f.Unknown, err.Error())
			continue
		}
		var x networkXML
		if err := xml.Unmarshal(out, &x); err != nil || x.Name != name || !uuidRE.MatchString(x.UUID) {
			f.Unknown = append(f.Unknown, fmt.Sprintf("virsh net-dumpxml %s: no name, UUID and bridge: %v", name, err))
			continue
		}
		n := FoundNetwork{Name: name, UUID: x.UUID, Bridge: x.Bridge.Name, Active: slices.Contains(active, name)}
		want, isLab := bridges[name]
		switch {
		case strings.HasPrefix(name, lab.DomainPrefix) && !isLab:
			refuse = append(refuse, fmt.Errorf("network %s has the lab prefix, but is no lab network", name))
			continue
		case isLab && n.Bridge != want:
			refuse = append(refuse, fmt.Errorf("network %s has bridge %q, not the lab's %s", name, n.Bridge, want))
			continue
		case !isLab && !slices.Contains(slices.Collect(maps.Values(bridges)), n.Bridge):
			continue
		case !isLab:
			n.MetaErr = "a network other than the lab's on a lab bridge"
		default:
			n.Meta, err = lab.ParseLabMetadata(out)
			if notLab, ok := errors.AsType[*lab.NotLabError](err); ok {
				n.MetaErr = notLab.Reason
			} else if err != nil {
				f.Unknown = append(f.Unknown, fmt.Sprintf("virsh net-dumpxml %s: %v", name, err))
				continue
			}
		}
		f.Networks = append(f.Networks, n)
	}
	return errors.Join(refuse...)
}

// discoverTable records whether the lab table is loaded. A failed or
// unreadable listing makes it unknown, never absent.
func discoverTable(ctx context.Context, e Env, f *Found) {
	out, err := e.sudo(ctx, "nft", "list", "tables")
	if err != nil {
		f.Unknown = append(f.Unknown, err.Error())
		return
	}
	tables, err := tableLines(out)
	if err != nil {
		f.Unknown = append(f.Unknown, err.Error())
		return
	}
	if !slices.Contains(tables, labTable) {
		return
	}
	if out, err = e.sudo(ctx, "nft", "-s", "list", "table", "bridge", "dravoip_lab"); err != nil {
		f.Unknown = append(f.Unknown, err.Error())
		return
	}
	sum := sha256.Sum256(out)
	f.Table = FoundTable{Present: true, StatelessSHA256: hex.EncodeToString(sum[:]), listing: out}
}

// injectorPaths show the injection point's tap and namespace, as lab.InjectorDown orders them.
var injectorPaths = []string{"/sys/class/net/" + lab.InjectorTap, "/run/netns/" + lab.InjectorNetns}

// injectorHere reports whether the injection point's tap or namespace is
// on the host. A failed Lstat is an error, never absent.
func injectorHere() (bool, error) {
	for _, p := range injectorPaths {
		_, err := lstat(p)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

// tableLines reads nft list tables, one table <family> <name> per line.
func tableLines(out []byte) ([]string, error) {
	var tables []string
	for l := range strings.Lines(string(out)) {
		if l = strings.TrimSuffix(l, "\n"); l == "" {
			continue
		}
		if f := strings.Fields(l); len(f) != 3 || f[0] != "table" || l != strings.Join(f, " ") {
			return nil, fmt.Errorf("nft list tables printed %q, not table <family> <name>", l)
		}
		tables = append(tables, l)
	}
	return tables, nil
}

// FoundFile is lab.ImageDir, its boot directory or a file in them.
type FoundFile struct {
	Path     string
	Mode     fs.FileMode
	UID, GID uint32
}

// lstat is os.Lstat; tests replace it.
var lstat = os.Lstat

var bootVersionRE = regexp.MustCompile(`^[A-Za-z0-9.+-]{1,64}$`)

// imageFile returns the class of p, a lab file in lab.ImageDir, and the
// path it is recorded under, which differs only for a serial log that
// virtlogd rotated. It returns "" for any other path.
func imageFile(l lab.Lab, p string) (class, recorded string) {
	rel, ok := strings.CutPrefix(p, lab.ImageDir+"/")
	if !ok {
		return "", ""
	}
	if name, ok := strings.CutPrefix(rel, "boot/"); ok {
		for _, prefix := range []string{"vmlinuz-", "initrd.img-"} {
			if v, ok := strings.CutPrefix(name, prefix); ok && bootVersionRE.MatchString(v) {
				return "boot", p
			}
		}
		return "", ""
	}
	for _, vm := range l.Names() {
		switch {
		case rel == vm+".qcow2":
			return "disk", p
		case rel == vm+"-seed.iso":
			return "seed", p
		case rel == vm+"-serial.log":
			return "serial-log", p
		case len(rel) == len(vm)+len("-serial.log.0") && strings.HasPrefix(rel, vm+"-serial.log.") && isDigit(rel[len(rel)-1]):
			return "serial-log", lab.SerialPath(vm)
		}
	}
	return "", ""
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func statFile(p string) (FoundFile, error) {
	fi, err := lstat(p)
	if err != nil {
		return FoundFile{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return FoundFile{}, fmt.Errorf("lstat %s gave no owner", p)
	}
	return FoundFile{Path: p, Mode: fi.Mode(), UID: st.Uid, GID: st.Gid}, nil
}

// discoverFiles adds lab.ImageDir, its boot directory and their files. The
// operator may search the image directory but not read it, so names come
// from ls -1A as root, dot files included, and types from the operator's
// own Lstat. A name the lab does not use or a file of another type is an
// error; a failed ls or Lstat is unknown, and only ENOENT for
// lab.ImageDir itself means there are no lab files.
func discoverFiles(ctx context.Context, e Env, f *Found) error {
	var refuse []error
	for dirs := []string{lab.ImageDir}; len(dirs) > 0; dirs = dirs[1:] {
		dir, err := statFile(dirs[0])
		switch {
		case errors.Is(err, fs.ErrNotExist) && dirs[0] == lab.ImageDir:
			return nil
		case err != nil:
			f.Unknown = append(f.Unknown, err.Error())
			continue
		case !dir.Mode.IsDir():
			refuse = append(refuse, fmt.Errorf("%s is %v, not a directory", dir.Path, dir.Mode))
			continue
		}
		f.Files = append(f.Files, dir)
		out, err := e.sudo(ctx, "ls", "-1A", "--", dir.Path)
		if err != nil {
			f.Unknown = append(f.Unknown, err.Error())
			continue
		}
		for name := range strings.Lines(string(out)) {
			p := dir.Path + "/" + strings.TrimSuffix(name, "\n")
			if p == lab.ImageDir+"/boot" {
				dirs = append(dirs, p)
				continue
			}
			if class, _ := imageFile(e.Lab, p); class == "" {
				refuse = append(refuse, fmt.Errorf("%s is no lab file", p))
				continue
			}
			file, err := statFile(p)
			switch {
			case err != nil:
				f.Unknown = append(f.Unknown, err.Error())
			case !file.Mode.IsRegular():
				refuse = append(refuse, fmt.Errorf("%s is %v, not a regular file", p, file.Mode))
			default:
				f.Files = append(f.Files, file)
			}
		}
	}
	return errors.Join(refuse...)
}
