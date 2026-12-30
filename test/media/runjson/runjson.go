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

// Package runjson reads and writes run.json, the record of one test run
// that its evidence bundle is judged from.
//
// Decode is strict: it rejects unknown fields and any version but
// SchemaVersion. A writer is any program of this repository, Go or script,
// that writes run.json outside a test; g0run m01 is the first, so
// versions 1 to 10 are frozen: every new or changed field, enum value or
// validation rule bumps SchemaVersion, so that the version tells a reader
// which rules a file was written under. Older files are read with the
// commit that froze their version.
package runjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// SchemaVersion is the only version Decode accepts and Encode writes.
const SchemaVersion = 10

// RunID is the UTC time the ID was made, to the second, and four random
// hex digits. That time is not later than Start.
type RunID string

// Variant names a variant of a case, such as port-block or 1.5s.
type Variant string

// Role says whether a series of a formal case is one of its formal rounds
// or a diagnostic rerun of an earlier one.
type Role string

// Purpose says why a run was made. A check counts toward no baseline.
type Purpose string

// Environment is where a run ran.
type Environment string

// SHA256 is a SHA-256 in lowercase hex.
type SHA256 string

// Commit is a commit of this repository, whose object names are SHA-256.
type Commit string

// UpstreamCommit is a commit of an upstream repository: SHA-1 or SHA-256.
type UpstreamCommit string

// ImageID is a container image ID with its sha256: prefix.
type ImageID string

// ID names a file, capture or injection; the three share one namespace.
type ID string

// Reason is "<category>/<item>: <text>". The text is printable ASCII and
// starts with other than a space. A writer escapes other text first, for
// example with strconv.QuoteToASCII, and prints a time.Duration in ms
// rather than with %v, which writes µs.
type Reason string

// Text is the output of a program, the content of a file or an argument
// of a process. Unlike any other string, it may hold line feeds and tabs.
type Text string

// VerdictValue is the verdict of a run. FLAKY and PENDING are verdicts
// of a case only.
type VerdictValue string

// Cause says where a failure comes from.
type Cause string

// Declared is the outcome a G0 item declares.
type Declared string

// Verdict is the verdict of a formal run.
type Verdict struct {
	Value   VerdictValue `json:"value"`
	Cause   Cause        `json:"cause,omitempty"`
	Reasons []Reason     `json:"reasons,omitempty"`
	// RerunRequired is set on a run blocked by maintenance that does not
	// replace one; it runs again once, outside the limit on reruns.
	RerunRequired bool `json:"rerunRequired,omitzero"`
}

// Outcome compares a baseline or robustness run with what its item
// declares.
type Outcome struct {
	Declared Declared `json:"declared"`
	// DeclaredReasons are the item's reasons for void or injection-invalid.
	DeclaredReasons []Reason `json:"declaredReasons,omitempty"`
	// Reasons are all the reasons the analyzer found.
	Reasons []Reason `json:"reasons,omitempty"`
	Holds   bool     `json:"holds"`
	// NotCounted says why the run does not count.
	NotCounted []Reason `json:"notCounted,omitempty"`
}

// Calibration says whether a calibration run counts toward the
// thresholds.
type Calibration struct {
	Included       bool   `json:"included"`
	ExcludedReason Reason `json:"excludedReason,omitempty"`
}

// SmokeCheck is one check of a smoke run.
type SmokeCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Error  string `json:"error,omitempty"`
}

// RerunCategory says why an earlier run was run again.
type RerunCategory string

// Rerun is an earlier run of the case that this run replaces.
type Rerun struct {
	RunID    RunID         `json:"runID"`
	Category RerunCategory `json:"category"`
	Reasons  []Reason      `json:"reasons,omitempty"`
}

// Commits are the commits a run used.
type Commits struct {
	// Test is the commit the test ran from; on a pull request, its head.
	Test Commit `json:"test"`
	// TestDirty is set if the worktree had uncommitted changes.
	TestDirty bool   `json:"testDirty,omitzero"`
	Analyzer  Commit `json:"analyzer"`
	// Lab is the commit the lab was built from.
	Lab Commit `json:"lab,omitempty"`
}

// SeedControl is something the seed decides.
type SeedControl string

// Seed is the seed of a run and what it decides. Its value is at most
// 2^53-1, so that readers that hold numbers as doubles read it exactly.
type Seed struct {
	Value    uint64        `json:"value"`
	Controls []SeedControl `json:"controls,omitempty"`
}

// Resolved is what the seed does not decide: Call-IDs and relay ports.
type Resolved struct {
	CallIDs    []string    `json:"callIDs,omitempty"`
	RelayPorts []RelayPort `json:"relayPorts,omitempty"`
}

// PortComponent is what a relay port carries, RTP or RTCP.
type PortComponent string

// RelayPort is a port a relay chose for a call. A relay takes an RTP and
// an RTCP port towards each UA of the call, so UA names the UA the port
// faces. A run may list the RTP ports only.
type RelayPort struct {
	Relay     string        `json:"relay"`
	CallID    string        `json:"callID"`
	UA        string        `json:"ua"`
	Component PortComponent `json:"component"`
	Port      int           `json:"port"`
}

// Events counts the events of a run. NGCommands counts the distinct
// cookies of NGRequests: a retransmission reuses the cookie of its
// request.
type Events struct {
	Calls           int `json:"calls"`
	NGCommands      int `json:"ngCommands"`
	FaultInjections int `json:"faultInjections"`
}

// NGRequest is an NG request Kamailio sent to a relay, pings included, as
// captured. At is the capture time of its datagram or, for a fragmented
// one, of the fragment that completed it; Bytes counts the cookie, the
// space and the bencoded dictionary.
type NGRequest struct {
	At      time.Time `json:"at"`
	Relay   string    `json:"relay"`
	Command string    `json:"command"`
	Bytes   int       `json:"bytes"`
}

// FileKind says what an evidence file holds.
type FileKind string

// RelPath is a slash-separated path relative to the run directory. Each
// element starts with a lowercase letter or digit and continues with those,
// dot, underscore and hyphen. It has no . or .. element, drive,
// backslash, control character or uppercase letter, so it stays inside
// the run directory when joined to it, and no two paths differ only in
// case. A writer chooses names that fit: in lower case and without a +,
// which a kernel version or an API kind would bring.
type RelPath string

// File is an evidence file.
type File struct {
	ID     ID       `json:"id"`
	Kind   FileKind `json:"kind"`
	Path   RelPath  `json:"path"`
	SHA256 SHA256   `json:"sha256"`
	Bytes  int64    `json:"bytes"`
}

// Name is a name in the test topology, such as ua-a, relay-1 or worker-a,
// or the role of a machine, such as lab-host.
type Name string

// UA is a pjsua user agent. Host is the machine it runs on, a host in
// build.kernels: g0a-host in G0a, a VM in G0b and the lab. Argv is pjsua's
// own, without pjsua-wrapper.
// WAV, Log, Stdout and WAVPoll are file IDs; Log may be missing if the UA
// was killed, and the others if its container was: then they are
// unmeasured, and the run cannot pass.
type UA struct {
	Name    Name     `json:"name"`
	Host    Name     `json:"host"`
	Image   ImageID  `json:"image"`
	Argv    []string `json:"argv,omitempty"`
	WAV     ID       `json:"wav,omitempty"`
	Log     ID       `json:"log,omitempty"`
	Stdout  ID       `json:"stdout,omitempty"`
	WAVPoll ID       `json:"wavPoll,omitempty"`
}

// Process is a process the test started, such as a relay. Host is the
// machine it runs on, as for a UA. Argv is Text, as a script given to
// sh -c spans lines.
type Process struct {
	Name  Name    `json:"name"`
	Host  Name    `json:"host"`
	Image ImageID `json:"image"`
	Argv  []Text  `json:"argv,omitempty"`
}

// Texts converts s, such as an argv, to Text.
func Texts(s []string) []Text {
	if s == nil {
		return nil
	}
	t := make([]Text, len(s))
	for i, v := range s {
		t[i] = Text(v)
	}
	return t
}

// SnapshotTime is a snapshot.debian.org time, such as 20261201T000000Z.
type SnapshotTime string

// Build holds the build inputs of the run.
type Build struct {
	Images  []Image     `json:"images,omitempty"`
	Pjsua   *PjsuaBuild `json:"pjsua,omitempty"`
	Tools   Tools       `json:"tools"`
	Kernels []Kernel    `json:"kernels,omitempty"`
	// Platform and Kubernetes are set for the lab and its clusters.
	Platform   *Platform   `json:"platform,omitempty"`
	Kubernetes *Kubernetes `json:"kubernetes,omitempty"`
}

// Platform is the virtualization platform of the lab.
type Platform struct {
	Libvirt  string `json:"libvirt"`
	QEMU     string `json:"qemu"`
	CPUModel string `json:"cpuModel"`
	// BareMetal says that the lab host is no VM.
	BareMetal bool `json:"bareMetal,omitempty"`
}

// Kubernetes records the cluster a run used.
type Kubernetes struct {
	Version                string          `json:"version"`
	Containerd             string          `json:"containerd"`
	Runc                   string          `json:"runc"`
	CNIPlugins             string          `json:"cniPlugins,omitempty"`
	Flannel                string          `json:"flannel,omitempty"`
	HelmChart              string          `json:"helmChart,omitempty"`
	FeatureGates           map[string]bool `json:"featureGates,omitempty"`
	KubeletConfigSHA256    SHA256          `json:"kubeletConfigSHA256"`
	ContainerdConfigSHA256 SHA256          `json:"containerdConfigSHA256"`
	SystemdCgroup          bool            `json:"systemdCgroup"`
}

// Tools holds the versions of the tools the run used.
type Tools struct {
	Tcpdump          string `json:"tcpdump"`
	Libpcap          string `json:"libpcap"`
	Go               string `json:"go"`
	ContainerRuntime string `json:"containerRuntime"`
	Pjsua            string `json:"pjsua,omitempty"`
	SIPp             string `json:"sipp,omitempty"`
	// Nftclock is the SHA-256 of the nftclock binary, which is to be
	// mounted into the containers rather than built into an image.
	Nftclock SHA256 `json:"nftclock,omitempty"`
}

// KernelRole is the role of a machine.
type KernelRole string

// Kernel is the kernel of one machine. Host is the role, or for a VM its
// name in the topology, never a hostname.
type Kernel struct {
	Host    Name       `json:"host"`
	Role    KernelRole `json:"role"`
	Release string     `json:"release"`
	Boot    *VMBoot    `json:"boot,omitempty"`
}

// VMBoot is how a lab VM booted, taken from virsh dumpxml and hashed just
// before the run. ProcCmdline is /proc/cmdline in the VM, and Record the
// ID of the boot-check file.
type VMBoot struct {
	KernelPath   string `json:"kernelPath"`
	InitrdPath   string `json:"initrdPath"`
	Cmdline      string `json:"cmdline"`
	KernelSHA256 SHA256 `json:"kernelSHA256"`
	InitrdSHA256 SHA256 `json:"initrdSHA256"`
	ProcCmdline  string `json:"procCmdline"`
	Record       ID     `json:"record"`
}

// CfgReadAt says whether a value was read at the start or end of a run.
type CfgReadAt string

// Kamailio records the Kamailio of a run, by its config at the end; the
// CfgReads at the start name that one's file. Modparams holds the
// effective values, as numbers in strings.
type Kamailio struct {
	Image      ImageID           `json:"image"`
	CfgSHA256  SHA256            `json:"cfgSHA256"`
	SetsSHA256 SHA256            `json:"setsSHA256"`
	Modparams  map[string]string `json:"modparams,omitempty"`
	CfgReads   []CfgRead         `json:"cfgReads,omitempty"`
}

// G2 records what a lab run of g2.cfg took from its Kamailio and the
// executor beside it. GuardLines counts the lines of each g2.cfg guard
// in Kamailio's log, Replies403 its G2-FORBIDDEN lines; both are absent
// when that log could not be counted, which voids path-kamailio-guards.
// SetAuthority and ControlTerm name api-snapshot files.
type G2 struct {
	WitnessSource WitnessSource    `json:"witnessSource"`
	ExecutorImage PodImage         `json:"executorImage"`
	UAListSHA256  SHA256           `json:"uaListSHA256"`
	GuardLines    map[string]int64 `json:"guardLines,omitempty"`
	Replies403    *int64           `json:"replies403,omitempty"`
	SetAuthority  ID               `json:"setAuthority"`
	ControlTerm   ID               `json:"controlTerm"`
}

// PodImage is the image a Pod's container ran: Ref is the image of the
// container in the Pod's spec, Digest the part after '@' of the imageID
// in its status (containerd gives repo@sha256:... for an image with a
// repo digest).
type PodImage struct {
	Ref    string  `json:"ref"`
	Digest ImageID `json:"digest"`
}

// WitnessSource is where voip-controller reads Kamailio's witness.
type WitnessSource string

// CfgSource says how a configuration value was established.
type CfgSource string

// CfgRead is a configuration value of the running Kamailio: read back over
// RPC, or, with Source config and the Reason, taken from the config file
// the run's Kamailio ran, as for a variable the RPC refuses to read.
type CfgRead struct {
	At     CfgReadAt `json:"at"`
	Group  string    `json:"group"`
	Name   string    `json:"name"`
	Value  string    `json:"value"`
	Source CfgSource `json:"source,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

// Image is a container image the run used. We build those whose Ref
// starts with OurImages and record their inputs, since nobody else can
// fetch them by digest; the others are pulled by RepoDigest.
//
// hack/build-images.sh writes the inputs of an image we build to
// _output/images/<name>.json in another form. Ref is its image; ID is
// "sha256:" and its imageID; Base, AptSnapshot, and Upstream's Version and
// Commit are as there. Patch.Description is its upstream.patch, and
// Patch.SHA256 its upstream.patchSHA256, the hash of flush-patch.txt in
// /usr/share/dra-voip/build-inputs/ of the image, which is
// Patch.Content. SBOM names a copy of sbom.txt from the same directory,
// whose hash is its sbomSHA256.
type Image struct {
	Name        string       `json:"name"`
	Ref         string       `json:"ref"`
	ID          ImageID      `json:"id"`
	RepoDigest  PinnedRef    `json:"repoDigest,omitempty"`
	Base        PinnedRef    `json:"base,omitempty"`
	AptSnapshot *AptSnapshot `json:"aptSnapshot,omitempty"`
	Upstream    Upstream     `json:"upstream"`
	SBOM        ID           `json:"sbom,omitempty"`
}

// PinnedRef is an image reference pinned by digest, such as
// docker.io/library/debian:trixie-slim@sha256:<digest>. A tag in it is in
// lower case.
type PinnedRef string

// OurImages prefixes the references of the images we build.
const OurImages = "localhost/dra-voip/"

// AptSnapshot holds the snapshot times of the Debian archives.
type AptSnapshot struct {
	Debian         SnapshotTime `json:"debian"`
	DebianSecurity SnapshotTime `json:"debianSecurity"`
}

// Upstream is the upstream source of an image. FromPackages marks an image
// we build from distribution packages alone, with no source of its own,
// such as nft-helper; Version then names the main package's version.
type Upstream struct {
	Version      string         `json:"version"`
	Commit       UpstreamCommit `json:"commit,omitempty"`
	Patch        *Patch         `json:"patch,omitempty"`
	FromPackages bool           `json:"fromPackages,omitzero"`
}

// Patch is text the build inserts into the upstream source.
type Patch struct {
	Description string `json:"description"`
	Content     Text   `json:"content"`
	SHA256      SHA256 `json:"sha256"`
}

// ConfBackend is the conference bridge backend of pjmedia, by the name of
// its macro, as the pjsua image prints it.
type ConfBackend string

// PjsuaBuild records how pjsua was built, from configure-args.txt,
// conf-backend.txt and config-site.sha256 in
// /usr/share/dra-voip/build-inputs/ of the pjsua image.
type PjsuaBuild struct {
	ConfigureArgs     []string    `json:"configureArgs,omitempty"`
	ConferenceBackend ConfBackend `json:"conferenceBackend"`
	ConfigSiteSHA256  SHA256      `json:"configSiteSHA256"`
}

// Capture is one tcpdump capture point. Tcpdump and Libpcap are the
// versions on the capture's host, which may differ from build.tools on a
// VM, so Validate does not compare them. Filter is empty in G0, but on a
// G0b relay VM's capture of lo, the NG backend; FilterSHA256 is the hash
// of a filter that is set, and FilterValidation the file showing on
// labeled samples that it keeps the expected and the unexpected paths.
// KernelDrops is null when tcpdump printed no statistics;
// DroppedByInterface is null when tcpdump printed no such count, which it
// leaves out when the count is 0. Lost is why the pcap may lack a datagram
// that tcpdump captured, empty if it lacks none. LastPacketAt is the time
// of the last complete record of the pcap, null if it has none.
type Capture struct {
	ID                 ID              `json:"id"`
	Host               Name            `json:"host"`
	Netns              string          `json:"netns"`
	Interface          string          `json:"interface"`
	LinkType           LinkType        `json:"linkType"`
	Tcpdump            string          `json:"tcpdump"`
	Libpcap            string          `json:"libpcap"`
	Filter             string          `json:"filter"`
	FilterSHA256       SHA256          `json:"filterSHA256,omitempty"`
	Snaplen            int             `json:"snaplen"`
	ImmediateMode      bool            `json:"immediateMode"`
	Start              time.Time       `json:"start"`
	End                time.Time       `json:"end"`
	Stderr             Text            `json:"stderr"`
	Stop               CaptureStop     `json:"stop"`
	LastPacketAt       *time.Time      `json:"lastPacketAt"`
	TailComplete       bool            `json:"tailComplete"`
	StatsPrinted       bool            `json:"statsPrinted"`
	KernelDrops        *int            `json:"kernelDrops"`
	DroppedByInterface *int            `json:"droppedByInterface"`
	Lost               string          `json:"lost,omitempty"`
	Promisc            []PromiscSample `json:"promisc,omitempty"`
	PCAP               ID              `json:"pcap"`
	StderrFile         ID              `json:"stderrFile"`
	TxDropped          *TxDropped      `json:"txDropped,omitempty"`
	FilterValidation   ID              `json:"filterValidation,omitempty"`
}

// LinkType is libpcap's name of a link type, as tcpdump prints it, such
// as EN10MB or LINUX_SLL2. capture.Stats.LinkType is gopacket's name,
// such as Ethernet for EN10MB, so a writer takes the name from tcpdump's
// stderr instead.
type LinkType string

// StopSignal is how a capture was stopped.
type StopSignal string

// CaptureStop is how tcpdump was stopped. At is when the signal was sent,
// null for none.
type CaptureStop struct {
	Signal   StopSignal `json:"signal"`
	At       *time.Time `json:"at"`
	ExitCode int        `json:"exitCode"`
}

// TxDropped is tx_dropped of the G0a bridge when the capture started and
// ended. Stats is the file of ip -s -j link output.
type TxDropped struct {
	Before int64 `json:"before"`
	After  int64 `json:"after"`
	Stats  ID    `json:"stats"`
}

// CaptureHealth says whether a capture point can back a judgment that it
// saw no packet. Validate recomputes each ok.
type CaptureHealth struct {
	Capture    ID         `json:"capture"`
	Ready      Ready      `json:"ready"`
	Continuity Continuity `json:"continuity"`
	Stop       StopHealth `json:"stop"`
	Drops      Drops      `json:"drops"`
	// DeliveryNote is set on the G0a bridge when tx_dropped grew during the
	// capture: what it saw may not have reached the UA.
	DeliveryNote DeliveryNote `json:"deliveryNote,omitempty"`
	// Expect is set on a G2 run's worker taps: the tap of the relay
	// Kamailio chose carries the call, the other stays idle. ng-backend
	// is a capture of the gate's NG connection to RTPengine; relay-vm one
	// on a relay VM's any interface, which also holds the gates' ingress
	// and the media ranges.
	Expect CaptureExpect `json:"expect,omitempty"`
}

// Ready says whether tcpdump listened before the call and holds it.
// ListeningAt is when tcpdump printed "listening on", CallStartAt when the
// first INVITE was sent and ConnectAt when the ACK reached the callee's
// side, null if the call did not connect.
type Ready struct {
	ListeningAt *time.Time `json:"listeningAt"`
	CallStartAt time.Time  `json:"callStartAt"`
	ConnectAt   *time.Time `json:"connectAt"`
	CarriesSIP  bool       `json:"carriesSIP"`
	InviteAndOK bool       `json:"inviteAndOK"`
	RTPBothWays bool       `json:"rtpBothWays"`
	OK          bool       `json:"ok"`
}

// Continuity is the control traffic a capture point saw.
// Control names it, such as "ua-b rtp", and is empty for a variant without
// any, such as a wrong advertised IP; its markers then stand in for it.
// Gaps are its pauses of over 100 ms; only the part after ConnectAt
// counts, and there are none if the call did not connect.
type Continuity struct {
	Control string   `json:"control"`
	Markers []Marker `json:"markers,omitempty"`
	Gaps    []Gap    `json:"gaps,omitempty"`
}

// Marker is a packet sent before or after the interval a judgment needs.
// SeenAt is null if the capture point did not see it.
type Marker struct {
	ID     string     `json:"id"`
	Side   MarkerSide `json:"side"`
	SentAt time.Time  `json:"sentAt"`
	SeenAt *time.Time `json:"seenAt"`
}

// MarkerSide says whether a marker precedes or follows the interval.
type MarkerSide string

// Gap is a pause in the control traffic.
type Gap struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// StopHealth says whether tcpdump stopped normally. IntervalEnd is the
// first BYE at the capture point, null if none was seen.
type StopHealth struct {
	IntervalEnd *time.Time `json:"intervalEnd"`
	OK          bool       `json:"ok"`
}

// Drops says whether tcpdump reported no kernel drops and the pcap lacks no
// datagram it captured (Capture.Lost).
type Drops struct {
	OK bool `json:"ok"`
}

// DeliveryNote notes a capture point's packets that may not have been
// delivered.
type DeliveryNote string

// CaptureExpect is what a capture point should see of the call.
type CaptureExpect string

// PromiscSample is whether the interface was promiscuous at a time.
type PromiscSample struct {
	At time.Time `json:"at"`
	On bool      `json:"on"`
}

// Direction is the RTP of one call from one UA to another.
// FirstRTPOffsetMs is the first RTP packet's time minus w0, null without
// either. OtherSSRCs are the SSRCs on the direction's 5-tuple other than
// the peer's, whose packets the loss counts leave out.
type Direction struct {
	CallID           string        `json:"callID"`
	From             Name          `json:"from"`
	To               Name          `json:"to"`
	FirstRTPOffsetMs *float64      `json:"firstRTPOffsetMs"`
	Loss             DirectionLoss `json:"loss"`
	OtherSSRCs       []OtherSSRC   `json:"otherSSRCs,omitempty"`
}

// Leg is a hop of a direction.
type Leg string

// OtherSSRC counts the packets of an SSRC that is not the peer's, and the
// legs it was seen on.
type OtherSSRC struct {
	SSRC    uint32 `json:"ssrc"`
	Packets int    `json:"packets"`
	Legs    []Leg  `json:"legs,omitempty"`
}

// DirectionLoss is the loss of a direction on each leg and end to end.
type DirectionLoss struct {
	SenderToRelay   LossResult `json:"senderToRelay"`
	RelayToReceiver LossResult `json:"relayToReceiver"`
	EndToEnd        LossResult `json:"endToEnd"`
}

// LossResult is rtp.Result in JSON, field by field.
type LossResult struct {
	Unestimable  string `json:"unestimable,omitempty"`
	Lost         int    `json:"lost"`
	Denominator  int    `json:"denominator"`
	Extra        int    `json:"extra"`
	Segments     int    `json:"segments"`
	ReceiverOnly bool   `json:"receiverOnly"`
	Gap          int    `json:"gap"`
	Sender       *Side  `json:"sender,omitempty"`
	Receiver     *Side  `json:"receiver,omitempty"`
	// CaptureIncomplete lists the captures that were not whole from the
	// connect to the first BYE; the counts stand.
	CaptureIncomplete []ID `json:"captureIncomplete,omitempty"`
}

// Side is rtp.Side: one capture's packets of a leg.
type Side struct {
	Packets    int `json:"packets"`
	Duplicates int `json:"duplicates"`
	Reordered  int `json:"reordered"`
	Conflicts  int `json:"conflicts"`
}

// InjectionKind is the kind of an injected fault.
type InjectionKind string

// Injection is an injected fault and when it took effect: EMin is the last
// reading before the effect and EMax the first after it, on Clock;
// EMinMain and EMaxMain move them to the main timeline, widened by
// EpsilonRelMs if Clock is a VM's. An unobserved one has no EMax.
type Injection struct {
	ID                ID            `json:"id"`
	Kind              InjectionKind `json:"kind"`
	Observer          string        `json:"observer"`
	Host              Name          `json:"host"`
	Clock             string        `json:"clock"`
	Target            *Target       `json:"target,omitempty"`
	Rule              string        `json:"rule,omitempty"`
	Observed          bool          `json:"observed"`
	NotObservedReason string        `json:"notObservedReason,omitempty"`
	EMin              *time.Time    `json:"eMin"`
	EMax              *time.Time    `json:"eMax"`
	Readings          ID            `json:"readings"`
	EpsilonRelMs      *float64      `json:"epsilonRelMs,omitempty"`
	// EpsilonRelEmpty is set in place of EpsilonRelMs when the two bounds
	// on the offset of a VM's clock did not intersect. The times on the
	// main timeline and the width are then null.
	EpsilonRelEmpty bool        `json:"epsilonRelEmpty,omitzero"`
	EMinMain        *time.Time  `json:"eMinMain"`
	EMaxMain        *time.Time  `json:"eMaxMain"`
	WidthMs         *float64    `json:"widthMs"`
	FinishedAt      *FinishedAt `json:"finishedAt,omitempty"`
	// DiedEvent says whether the runtime reported the container died. It
	// serves only to cross-check FinishedAt.
	DiedEvent  *bool       `json:"diedEvent,omitempty"`
	NFTCounter *NFTCounter `json:"nftCounter,omitempty"`
}

// FinishedAt is State.FinishedAt of a stopped container with its exit
// code, error and start, and whether it may bound the stop.
type FinishedAt struct {
	Value     time.Time `json:"value"`
	ExitCode  int       `json:"exitCode"`
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	Accepted  bool      `json:"accepted"`
	Reason    string    `json:"reason,omitempty"`
}

// Target is the process an injection stops, from /proc/<pid>/stat and
// /proc/<pid>/cmdline. StartTime is in clock ticks since boot, at most
// 2^53-1 as the seed is.
type Target struct {
	PID       int    `json:"pid"`
	StartTime uint64 `json:"startTime"`
	Cmdline   string `json:"cmdline"`
}

// NFTCounter is the hit count of the injected rule before and after.
type NFTCounter struct {
	Before int64 `json:"before"`
	After  int64 `json:"after"`
}

// Lab is the state of the lab around a run. The file IDs hold only this
// project's nft table and qdiscs; the host's nftables ruleset, its ip
// rules and one extra routing table those rules select are kept only as
// HostStateSHA256. NetemCalibration and TCQdisc are for a run that
// applied netem: a lab run with calls or a G0b robustness run.
type Lab struct {
	NetemCalibration ID                   `json:"netemCalibration,omitempty"`
	TCQdisc          ID                   `json:"tcQdisc,omitempty"`
	NFTRuleset       ID                   `json:"nftRuleset"`
	HostStateSHA256  SHA256               `json:"hostStateSHA256"`
	BridgeNetfilter  BridgeNetfilterState `json:"bridgeNetfilter"`
	// Boot is the boot baseline of the five lab VMs, taken when the lab
	// was built.
	Boot []BootBaseline `json:"boot,omitempty"`
	// Maintenance are the maintenance windows a tool worked out from the
	// records of the run. StealThreshold is the share of steal
	// time over which a second of the lab host opens one, copied from the
	// oracle settings; StealTime are the samples of the lab host and the
	// five VMs, of which only the host's open windows. A VM that the case
	// reverted during the run, Reverted, may have none.
	Maintenance    []Maintenance `json:"maintenance,omitempty"`
	StealThreshold float64       `json:"stealThreshold"`
	StealTime      []StealTime   `json:"stealTime,omitempty"`
	Reverted       *Reverted     `json:"reverted,omitempty"`
	// Monitors are the watches on the sources of maintenance windows, and
	// Measure the period they must cover: the probes from the first to
	// the last, on the host's clock.
	Monitors []Monitor `json:"monitors,omitempty"`
	Measure  *Interval `json:"measure,omitempty"`
	// KernelState is the kernel of the lab host and the five VMs before
	// and after the run.
	KernelState KernelState `json:"kernelState"`
}

// KernelState holds what the kernels declared and read before and after
// a run; After is empty for a run that did not start. TaintAdded is set
// if a machine gained a taint bit during the run.
type KernelState struct {
	Declared   KernelDeclared  `json:"declared"`
	Before     []KernelReading `json:"before,omitempty"`
	After      []KernelReading `json:"after,omitempty"`
	TaintAdded bool            `json:"taintAdded"`
}

// KernelDeclared is the taint and the releases a batch of baselines
// declares, copied from the oracle settings.
type KernelDeclared struct {
	Tainted  uint64        `json:"tainted"`
	Releases []HostRelease `json:"releases,omitempty"`
}

// HostRelease is the kernel release of a machine.
type HostRelease struct {
	Host    Name   `json:"host"`
	Release string `json:"release"`
}

// KernelReading is /proc/sys/kernel/tainted, uname -r and the boot ID of a
// machine, and the file they were read into.
type KernelReading struct {
	Host    Name   `json:"host"`
	Tainted uint64 `json:"tainted"`
	Release string `json:"release"`
	BootID  string `json:"bootID"`
	Record  ID     `json:"record"`
}

// MonitorEnd says how a monitor ended.
type MonitorEnd string

// Monitor is the watch on one source of maintenance windows: when it was
// ready, when it ran and its last good sample, on the host's clock, and
// how it ended. A journal source covers by the cursors of each machine's
// journal instead.
type Monitor struct {
	Source       MaintenanceSource `json:"source"`
	File         ID                `json:"file"`
	ReadyAt      *time.Time        `json:"readyAt"`
	From         time.Time         `json:"from"`
	To           time.Time         `json:"to"`
	LastSampleAt *time.Time        `json:"lastSampleAt"`
	EndReason    MonitorEnd        `json:"endReason"`
	Journals     []Journal         `json:"journals,omitempty"`
}

// Journal is the span a monitor read of Host's journal. Cursors are opaque, so
// CursorFromAt and CursorToAt record when each was read.
type Journal struct {
	Host         Name      `json:"host"`
	CursorFrom   string    `json:"cursorFrom"`
	CursorTo     string    `json:"cursorTo"`
	BootID       string    `json:"bootID"`
	CursorFromAt time.Time `json:"cursorFromAt"`
	CursorToAt   time.Time `json:"cursorToAt"`
}

// Interval is a period of time.
type Interval struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// MaintenanceSource is where a maintenance window comes from.
type MaintenanceSource string

// Maintenance is a maintenance window. Record is the file it was worked
// out from, and Detail the thresholds and sampling it used.
type Maintenance struct {
	ID     ID                `json:"id"`
	From   time.Time         `json:"from"`
	To     time.Time         `json:"to"`
	Source MaintenanceSource `json:"source"`
	Record ID                `json:"record"`
	Detail string            `json:"detail"`
}

// StealTime is the file of /proc/stat samples of one machine.
type StealTime struct {
	Host Name `json:"host"`
	File ID   `json:"file"`
}

// Reverted is the lab VM that a case's driver reverted to a snapshot during
// a smoke run, which takes the VM's own readings away, and when. Record is
// labctl's record of the step.
type Reverted struct {
	VM     Name      `json:"vm"`
	At     time.Time `json:"at"`
	Record ID        `json:"record"`
}

// BootBaseline is how a lab VM booted when the lab was built: the kernel
// and initrd libvirt gives it, their hashes and the command line, and
// uname -r and /proc/cmdline in the VM. BuildRecordSHA256 is the hash of
// the build record on the lab host, or of worker-c.json for worker-c.
type BootBaseline struct {
	VM                Name   `json:"vm"`
	KernelPath        string `json:"kernelPath"`
	InitrdPath        string `json:"initrdPath"`
	Cmdline           string `json:"cmdline"`
	KernelSHA256      SHA256 `json:"kernelSHA256"`
	InitrdSHA256      SHA256 `json:"initrdSHA256"`
	Release           string `json:"release"`
	ProcCmdline       string `json:"procCmdline"`
	BuildRecordSHA256 SHA256 `json:"buildRecordSHA256"`
}

// BridgeNetfilterState is the bridge netfilter check before and after a
// run. After may be null only for a run that did not start. Changed is
// set if the two differ in anything but At and File.
type BridgeNetfilterState struct {
	Before  BridgeNetfilter  `json:"before"`
	After   *BridgeNetfilter `json:"after"`
	Changed bool             `json:"changed"`
}

// BridgeNetfilter is one bridge netfilter check of the lab host. Global
// is null when br_netfilter is not loaded, since its sysctls exist only
// then; the per-bridge flags come from bridge.ko. OK is set if nothing
// sends bridged traffic through netfilter.
type BridgeNetfilter struct {
	At                      time.Time     `json:"at"`
	BrNetfilterLoaded       bool          `json:"brNetfilterLoaded"`
	Global                  *NFCall       `json:"global"`
	Bridges                 []BridgeFlags `json:"bridges,omitempty"`
	BridgeCtRules           bool          `json:"bridgeCtRules"`
	NfConntrackBridgeLoaded bool          `json:"nfConntrackBridgeLoaded"`
	File                    ID            `json:"file"`
	OK                      bool          `json:"ok"`
}

// NFCall holds the net.bridge.bridge-nf-call-* sysctls.
type NFCall struct {
	BridgeNfCallIptables  int `json:"bridgeNfCallIptables"`
	BridgeNfCallIp6tables int `json:"bridgeNfCallIp6tables"`
	BridgeNfCallArptables int `json:"bridgeNfCallArptables"`
}

// BridgeFlags holds the nf_call flags of one bridge.
type BridgeFlags struct {
	Name            string `json:"name"`
	NFCallIptables  int    `json:"nfCallIptables"`
	NFCallIp6tables int    `json:"nfCallIp6tables"`
	NFCallArptables int    `json:"nfCallArptables"`
}

// Clocks is the clock evidence of a G0b or lab run. R and LimitMs are
// copied from the oracle settings, so that run.json alone recomputes the
// gates. Set is the clock set: the VMs whose readings the run maps to the
// host's timeline.
type Clocks struct {
	R           float64       `json:"r"`
	LimitMs     float64       `json:"limitMs"`
	Set         []Name        `json:"set"`
	Clocksource []Clocksource `json:"clocksource"`
	Probes      []Probes      `json:"probes,omitempty"`
	Chronyd     []Chronyd     `json:"chronyd,omitempty"`
	// DomainEvents is null for a run that did not start.
	DomainEvents *DomainEvents `json:"domainEvents"`
	// Tracking are chronyc tracking files, kept for diagnosis only.
	Tracking []ID `json:"tracking,omitempty"`
	// Convergence is the wait for chrony before the probes; null for a run
	// stopped before it.
	Convergence *Convergence `json:"convergence"`
}

// Convergence is the wait of each VM of the clock set for its chrony to
// converge. Params are copied from the oracle settings.
type Convergence struct {
	Params ConvergeParams  `json:"params"`
	VMs    []VMConvergence `json:"vms,omitempty"`
}

// ConvergeParams says when chrony has converged and how long to wait.
type ConvergeParams struct {
	RefID          string  `json:"refID"`
	Leap           string  `json:"leap"`
	MaxSkewPpm     float64 `json:"maxSkewPpm"`
	MaxSystemTimeS float64 `json:"maxSystemTimeS"`
	IntervalS      float64 `json:"intervalS"`
	MaxWaitS       float64 `json:"maxWaitS"`
}

// VMConvergence is the wait of one VM, on the host's clock. Samples is
// the chronyc tracking file of the wait and Last its last sample.
type VMConvergence struct {
	VM        Name           `json:"vm"`
	WaitFrom  time.Time      `json:"waitFrom"`
	WaitTo    time.Time      `json:"waitTo"`
	Samples   ID             `json:"samples"`
	Last      TrackingSample `json:"last"`
	Converged bool           `json:"converged"`
}

// TrackingSample is the part of chronyc tracking that convergence needs.
type TrackingSample struct {
	RefID       string  `json:"refID"`
	Leap        string  `json:"leap"`
	SkewPpm     float64 `json:"skewPpm"`
	SystemTimeS float64 `json:"systemTimeS"`
}

// Chronyd is the chronyd journal of the lab host or a VM over the probes.
// A cursor is opaque, so CursorFromAt and CursorToAt record when each was
// read, on the host's clock; From and To are the journal's own times,
// which may be off or step. Stepped is set if the log says chronyd
// stepped the clock.
type Chronyd struct {
	Host         Name      `json:"host"`
	Log          ID        `json:"log"`
	CursorFrom   string    `json:"cursorFrom"`
	CursorTo     string    `json:"cursorTo"`
	CursorFromAt time.Time `json:"cursorFromAt"`
	CursorToAt   time.Time `json:"cursorToAt"`
	BootIDFrom   string    `json:"bootIDFrom"`
	BootIDTo     string    `json:"bootIDTo"`
	From         time.Time `json:"from"`
	To           time.Time `json:"to"`
	Stepped      bool      `json:"stepped"`
}

// DomainEvents counts the pauses, resumes and migrations libvirt reported
// for the five lab VMs from From to To, on the host's clock.
type DomainEvents struct {
	File  ID        `json:"file"`
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	Count int       `json:"count"`
}

// Clocksource is the clocksource of the lab host or a VM of the set.
type Clocksource struct {
	Host  Name       `json:"host"`
	Role  KernelRole `json:"role"`
	Value string     `json:"value"`
}

// Probes sums up the clock probes of one VM. FirstAt, LastAt and the
// pre-run window are times of the host's clock; LastT2 and LastReadingAt
// are of the VM's. LastReadingAt and MaxEpsilonMs are null for a run that
// did not start.
type Probes struct {
	VM                 Name       `json:"vm"`
	File               ID         `json:"file"`
	Count              int        `json:"count"`
	Lost               int        `json:"lost"`
	Gaps               int        `json:"gaps"`
	FirstAt            time.Time  `json:"firstAt"`
	LastAt             time.Time  `json:"lastAt"`
	PreRun             PreRun     `json:"preRun"`
	LastT2             *time.Time `json:"lastT2"`
	LastReadingAt      *time.Time `json:"lastReadingAt"`
	MaxEpsilonMs       *float64   `json:"maxEpsilonMs"`
	EmptyIntersections int        `json:"emptyIntersections"`
	UncoveredReadings  int        `json:"uncoveredReadings"`
	Feasible           bool       `json:"feasible"`
	Steps              StepCounts `json:"steps"`
	FinalReported      bool       `json:"finalReported"`
	IdentityChanged    bool       `json:"identityChanged"`
	StepHappened       bool       `json:"stepHappened"`
}

// PreRun is the window probed before the run. WarmupT1 is the last
// answered probe sent before it, null if none.
type PreRun struct {
	From      time.Time  `json:"from"`
	To        time.Time  `json:"to"`
	WarmupT1  *time.Time `json:"warmupT1"`
	EpsilonMs float64    `json:"epsilonMs"`
}

// StepCounts are the first and last step counts of each side.
type StepCounts struct {
	HostFirst int64 `json:"hostFirst"`
	HostLast  int64 `json:"hostLast"`
	VMFirst   int64 `json:"vmFirst"`
	VMLast    int64 `json:"vmLast"`
}

// JudgmentKind is what a judgment checks.
type JudgmentKind string

// JudgmentResult is the result of a judgment.
type JudgmentResult string

// Judgment is one conclusion of the analyzer and the evidence it rests
// on: file, capture and injection IDs, and the span of their times on the
// main timeline, both ends included. Direction is null for a judgment
// about the run as a whole. InEventUncertainty is set for a frequency
// found within an event's bounds, where no cell can be told.
// MaintenanceSensitive says whether maintenance could have
// caused the result; Validate recomputes it.
type Judgment struct {
	ID                   ID             `json:"id"`
	Direction            *DirectionKey  `json:"direction"`
	Kind                 JudgmentKind   `json:"kind"`
	Result               JudgmentResult `json:"result"`
	Reasons              []Reason       `json:"reasons,omitempty"`
	Evidence             []ID           `json:"evidence,omitempty"`
	EvidenceFrom         *time.Time     `json:"evidenceFrom"`
	EvidenceTo           *time.Time     `json:"evidenceTo"`
	InEventUncertainty   bool           `json:"inEventUncertainty"`
	MaintenanceSensitive bool           `json:"maintenanceSensitive"`
	// MaintenanceWindows are the IDs of the maintenance windows that
	// overlap the span of the evidence; Validate recomputes them.
	MaintenanceWindows []ID `json:"maintenanceWindows,omitempty"`
}

// DirectionKey names a direction of directions.
type DirectionKey struct {
	CallID string `json:"callID"`
	From   Name   `json:"from"`
	To     Name   `json:"to"`
}

// G0aNetns is the network namespace of the G0a bridge.
type G0aNetns string

// G0aBridgeNetfilter is the bridge netfilter state of the G0a netns:
// the modules on the host, that netns's sysctls, null when
// br_netfilter is not loaded, and the bridge's flags. Ruleset, IPFrag and
// Load are read before and after the capture; After is null for a run
// that did not start. Containers counts the running containers of the
// G0a podman instance and those on internal networks, as clues only.
// Nothing here has an ok: G0a does not change that netns.
type G0aBridgeNetfilter struct {
	Netns                   G0aNetns    `json:"netns"`
	BrNetfilterLoaded       bool        `json:"brNetfilterLoaded"`
	NfConntrackBridgeLoaded bool        `json:"nfConntrackBridgeLoaded"`
	Global                  *NFCall     `json:"global"`
	Bridge                  BridgeFlags `json:"bridge"`
	Ruleset                 RulesetPair `json:"ruleset"`
	IPFrag                  IPFragPair  `json:"ipFrag"`
	Containers              *Containers `json:"containers,omitempty"`
	Load                    LoadPair    `json:"load"`
}

// RulesetPair is the nft ruleset of the netns before and after.
type RulesetPair struct {
	Before Ruleset  `json:"before"`
	After  *Ruleset `json:"after"`
}

// Changed reports whether the netns gained or lost rules that use ct or
// a chain of type nat during the capture.
func (p RulesetPair) Changed() bool {
	return p.After != nil && (p.Before.CtRules != p.After.CtRules || p.Before.NatChain != p.After.NatChain)
}

// Ruleset says whether a ruleset has rules that use ct and a chain of
// type nat, with the SHA-256 of its text, which run.json does not hold.
type Ruleset struct {
	CtRules       bool   `json:"ctRules"`
	NatChain      bool   `json:"natChain"`
	RulesetSHA256 SHA256 `json:"rulesetSHA256"`
}

// IPFragPair is the IP reassembly and fragmentation counts before and after.
type IPFragPair struct {
	Before IPFrag  `json:"before"`
	After  *IPFrag `json:"after"`
}

// IPFrag holds six Ip counts of /proc/net/snmp.
type IPFrag struct {
	ReasmReqds  int64 `json:"reasmReqds"`
	ReasmOKs    int64 `json:"reasmOKs"`
	ReasmFails  int64 `json:"reasmFails"`
	FragOKs     int64 `json:"fragOKs"`
	FragFails   int64 `json:"fragFails"`
	FragCreates int64 `json:"fragCreates"`
}

// Containers counts running containers and those on internal networks.
type Containers struct {
	Running  int `json:"running"`
	Internal int `json:"internal"`
}

// LoadPair is the host's load before and after.
type LoadPair struct {
	Before Load  `json:"before"`
	After  *Load `json:"after"`
}

// Load is some avg10 of /proc/pressure/cpu and the three load averages.
type Load struct {
	SomeAvg10 float64 `json:"someAvg10"`
	Load1     float64 `json:"load1"`
	Load5     float64 `json:"load5"`
	Load15    float64 `json:"load15"`
}

// Run is the content of run.json.
type Run struct {
	SchemaVersion int     `json:"schemaVersion"`
	CaseID        string  `json:"caseID"`
	Variant       Variant `json:"variant,omitempty"`
	RunID         RunID   `json:"runID"`
	// Attempt counts the runs of the case, from 1.
	Attempt int `json:"attempt"`
	// Series numbers the rounds of three attempts of a formal case, from 1;
	// PlanSHA256 is the SHA-256 of the case's run plan. Role says whether
	// the series is a formal round or a diagnostic rerun, and Diagnoses is
	// the earlier series a diagnostic one looks into. All four are set for
	// formal runs only.
	Series      int         `json:"series,omitempty"`
	PlanSHA256  SHA256      `json:"planSHA256,omitempty"`
	Role        Role        `json:"role,omitempty"`
	Diagnoses   int         `json:"diagnoses,omitempty"`
	Purpose     Purpose     `json:"purpose"`
	Environment Environment `json:"environment"`
	// Start is when the run began. The run ID is made before that.
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	// NotStarted has one reason per pre-run check that failed.
	NotStarted []Reason `json:"notStarted,omitempty"`

	// Exactly one result fits each purpose: Verdict for formal runs,
	// Outcome for baseline and robustness runs, Calibration and Smoke for
	// their own. Smoke starts with the check called run.
	Verdict     *Verdict     `json:"verdict,omitempty"`
	Outcome     *Outcome     `json:"outcome,omitempty"`
	Calibration *Calibration `json:"calibration,omitempty"`
	Smoke       []SmokeCheck `json:"smoke,omitempty"`

	// Reruns are the earlier runs this one replaces.
	Reruns []Rerun `json:"reruns,omitempty"`

	Commits Commits `json:"commits"`
	// OracleSHA256 is the hash of oracle-v1.json, set for the media runs
	// that use it.
	OracleSHA256 SHA256   `json:"oracleSHA256,omitempty"`
	Seed         *Seed    `json:"seed,omitempty"`
	Resolved     Resolved `json:"resolved"`
	Events       Events   `json:"events"`
	// NGRequests is empty in a G0 run whose bridge capture may have lost
	// packets or whose pcap may lack some (Capture.Lost): the NG requests
	// are then unknown, not none.
	NGRequests []NGRequest `json:"ngRequests,omitempty"`

	// Files are the raw inputs of the judgments, for others to judge again.
	Files  []File    `json:"files,omitempty"`
	UAs    []UA      `json:"uas,omitempty"`
	Relays []Process `json:"relays,omitempty"`

	Build    Build     `json:"build"`
	Kamailio *Kamailio `json:"kamailio,omitempty"`
	G2       *G2       `json:"g2,omitempty"`
	Captures []Capture `json:"captures,omitempty"`
	// CaptureHealth has one entry per capture.
	CaptureHealth []CaptureHealth `json:"captureHealth,omitempty"`

	Directions []Direction `json:"directions,omitempty"`
	Injections []Injection `json:"injections,omitempty"`

	// Judgments are the conclusions the run is judged on.
	Judgments []Judgment `json:"judgments,omitempty"`

	// Clocks and Lab are set for G0b and lab runs.
	Clocks *Clocks `json:"clocks,omitempty"`
	Lab    *Lab    `json:"lab,omitempty"`
	// G0aBridgeNetfilter is the netfilter state of the G0a netns.
	G0aBridgeNetfilter *G0aBridgeNetfilter `json:"g0aBridgeNetfilter,omitempty"`
	// JBDelay is set only for T2.
	JBDelay *JBDelay `json:"jbDelay,omitempty"`
}

// JBOutcome is what T2 concludes from its jitter buffer delay.
type JBOutcome string

// JBDelay is T2's jitter buffer delay of ua-b's last RTP from relay-1
// before the stop, from its arrival at the bridge to its playout. Lower
// and upper bound it from Empty, ua-b's first log line of an empty jitter
// buffer after Arrival, and LatenessMs, how late that line's tick ran; the
// recording anchors bound it again through the last packet placed, at most
// two packets earlier. ua-b's log clock less the capture's
// is in [LogClockMinMs, LogClockMaxMs). A value not measured is null.
type JBDelay struct {
	Outcome       JBOutcome  `json:"outcome"`
	Reason        string     `json:"reason"`
	Arrival       *time.Time `json:"arrival"`
	Empty         *time.Time `json:"empty"`
	LatenessMs    *float64   `json:"latenessMs"`
	LowerMs       *float64   `json:"lowerMs"`
	UpperMs       *float64   `json:"upperMs"`
	AnchorLeastMs *float64   `json:"anchorLeastMs"`
	AnchorMostMs  *float64   `json:"anchorMostMs"`
	LogClockMinMs *float64   `json:"logClockMinMs"`
	LogClockMaxMs *float64   `json:"logClockMaxMs"`
}

// fieldError is a problem with the value at a JSON path.
type fieldError struct{ path, msg string }

// Error escapes what is not printable, so that data cannot add a line or
// a terminal control sequence.
func (e *fieldError) Error() string {
	s := strings.TrimPrefix(e.path+": "+e.msg, ": ")
	if !strings.ContainsFunc(s, notPrintable) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if notPrintable(r) {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func notPrintable(r rune) bool { return !unicode.IsPrint(r) || r == utf8.RuneError }

func join(path, name string) string { return strings.TrimPrefix(path+"."+name, ".") }

func index(path string, i int) string { return fmt.Sprintf("%s[%d]", path, i) }

// jsonField returns the JSON name of f and whether its key may be left out.
func jsonField(f reflect.StructField) (string, bool) {
	name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
	return name, opts == "omitempty" || opts == "omitzero"
}

// Decode reads one run.json and validates it. Keys are checked in the raw
// JSON, since a missing key and a zero value decode alike.
func Decode(r io.Reader) (Run, error) {
	dec := json.NewDecoder(r)
	var data json.RawMessage
	if err := dec.Decode(&data); err != nil {
		return Run{}, fmt.Errorf("run.json: %w", err)
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		return Run{}, errors.New("run.json: data after the object")
	}
	// The decoder would take each invalid byte for U+FFFD.
	if !utf8.Valid(data) {
		return Run{}, errors.New("run.json: is not valid UTF-8")
	}
	// Other versions may have other fields, so the version comes first.
	// The key is matched exactly; json.Unmarshal would ignore case.
	root := readValue(data)
	if v := version(root); v > 0 && v != SchemaVersion {
		return Run{}, fmt.Errorf("run.json: schemaVersion is %d; read it with the commit that froze version %d", v, v)
	}
	strict := json.NewDecoder(bytes.NewReader(data))
	strict.DisallowUnknownFields()
	var run Run
	if err := strict.Decode(&run); err != nil {
		return Run{}, fmt.Errorf("run.json: %w", err)
	}
	var errs []error
	checkKeys("", reflect.TypeFor[Run](), root, &errs)
	if len(errs) > 0 {
		return Run{}, errors.Join(errs...)
	}
	return run, run.Validate()
}

// member is a member of a JSON object.
type member struct {
	key   string
	value any
}

// readValue reads valid JSON in one pass: an object as its members in
// order, repeated keys too, an array as []any, a number as json.Number.
func readValue(data []byte) any {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return nextValue(dec)
}

func nextValue(dec *json.Decoder) any {
	tok, _ := dec.Token()
	switch tok {
	case json.Delim('{'):
		o := []member{}
		for dec.More() {
			k, _ := dec.Token()
			key, _ := k.(string)
			o = append(o, member{key, nextValue(dec)})
		}
		_, _ = dec.Token()
		return o
	case json.Delim('['):
		a := []any{}
		for dec.More() {
			a = append(a, nextValue(dec))
		}
		_, _ = dec.Token()
		return a
	}
	return tok
}

// version returns the schemaVersion of root, 0 if it is not an integer.
func version(root any) int {
	n, _ := members("", root, new([]error))["schemaVersion"].(json.Number)
	v, err := strconv.Atoi(string(n))
	if err != nil {
		return 0
	}
	return v
}

// checkKeys reports keys of v, which readValue read as a t, that are
// missing or unknown, and nulls where t is not a pointer.
func checkKeys(path string, t reflect.Type, v any, errs *[]error) {
	if v == nil {
		if t.Kind() != reflect.Pointer {
			*errs = append(*errs, &fieldError{path, "must not be null"})
		}
		return
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t.Kind() == reflect.Slice:
		elems, _ := v.([]any) // the decoder checked the shape
		for i, e := range elems {
			checkKeys(index(path, i), t.Elem(), e, errs)
		}
	case t.Kind() == reflect.String && (formats[t] != nil || enums[t] != nil):
		if s, ok := v.(string); ok && s == "" {
			*errs = append(*errs, &fieldError{path, "must not be an empty string"})
		}
	case t == reflect.TypeFor[time.Time]():
		if s, ok := v.(string); ok && !timePattern.MatchString(s) {
			*errs = append(*errs, &fieldError{path, s + " is not RFC 3339 in UTC ending in Z"})
		}
	case t.Kind() == reflect.Map:
		m := members(path, v, errs)
		for _, k := range slices.Sorted(maps.Keys(m)) {
			checkKeys(join(path, k), t.Elem(), m[k], errs)
		}
	case t.Kind() == reflect.Struct:
		m := members(path, v, errs)
		known := map[string]bool{}
		for f := range t.Fields() {
			name, optional := jsonField(f)
			known[name] = true
			if e, ok := m[name]; ok {
				checkKeys(join(path, name), f.Type, e, errs)
			} else if !optional {
				*errs = append(*errs, &fieldError{join(path, name), "missing"})
			}
		}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if !known[k] {
				// The decoder matches keys case-insensitively.
				*errs = append(*errs, &fieldError{join(path, k), "unknown field"})
			}
		}
	}
}

// members returns the members of the object v and reports repeated keys.
func members(path string, v any, errs *[]error) map[string]any {
	m := map[string]any{}
	o, _ := v.([]member) // the decoder checked the shape
	for _, e := range o {
		if _, ok := m[e.key]; ok {
			// Readers in other languages may keep the first, not the last.
			*errs = append(*errs, &fieldError{join(path, e.key), "appears twice"})
		}
		m[e.key] = e.value
	}
	return m
}

// Encode validates r and writes it indented by two spaces. It writes
// nothing if r is not valid.
func (r Run) Encode(w io.Writer) error {
	if err := r.Validate(); err != nil {
		return err
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return err
	}
	_, err := w.Write(b.Bytes())
	return err
}
