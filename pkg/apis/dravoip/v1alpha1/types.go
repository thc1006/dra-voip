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

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// EndpointOwnership names the machine that may publish the blocks of one
// (realm, localIP). Its name is <realm>.<localIP>.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type EndpointOwnership struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec   EndpointOwnershipSpec   `json:"spec"`
	Status EndpointOwnershipStatus `json:"status,omitzero"`
}

// EndpointOwnershipSpec is written by the administrator. Blocks and owners
// only grow.
type EndpointOwnershipSpec struct {
	Realm       string       `json:"realm"`
	LocalIP     string       `json:"localIP"`
	IPFamily    string       `json:"ipFamily"`
	Blocks      []BlockEntry `json:"blocks"`
	Owners      []Owner      `json:"owners"`
	Retired     bool         `json:"retired,omitzero"`
	ConflictAck int64        `json:"conflictAck,omitzero"`
}

// BlockEntry is one endpoint block on the record's IP.
type BlockEntry struct {
	Name          string       `json:"name"`
	AdvertisedIP  string       `json:"advertisedIP"`
	MediaFirst    int64        `json:"mediaFirst"`
	MediaLast     int64        `json:"mediaLast"`
	GateIngress   ListenerSpec `json:"gateIngress"`
	RelayBackend  ListenerSpec `json:"relayBackend"`
	KamailioSetID int32        `json:"kamailioSetID"`
	Authority     string       `json:"authority"`
	Retired       bool         `json:"retired,omitzero"`
}

// ListenerSpec is a socket a relay binds.
type ListenerSpec struct {
	Transport string `json:"transport"`
	BindIP    string `json:"bindIP"`
	Port      int32  `json:"port"`
}

// Owner is one entry of the ownership history; the last one is current.
type Owner struct {
	MachineUUID      string   `json:"machineUUID"`
	NodeName         string   `json:"nodeName"`
	Incarnation      int64    `json:"incarnation"`
	Reason           string   `json:"reason"`
	At               string   `json:"at"`
	FencingRef       string   `json:"fencingRef,omitempty"`
	RetiredClaimUIDs []string `json:"retiredClaimUIDs,omitempty"`
}

// EndpointOwnershipStatus is written by the current owner's node, except
// Witness, which the controller writes, and Conflicts, which any node may
// append to. A zero Generation or WriterIncarnation was never written.
type EndpointOwnershipStatus struct {
	Generation        int64          `json:"generation,omitzero"`
	TxnID             string         `json:"txnID,omitempty"`
	WriterIncarnation int64          `json:"writerIncarnation,omitzero"`
	BootNonce         string         `json:"bootNonce,omitempty"`
	WriteID           string         `json:"writeID,omitempty"`
	WitnessRequest    WitnessRequest `json:"witnessRequest,omitzero"`
	Witness           Witness        `json:"witness,omitzero"`
	RetiredBlocks     []RetiredBlock `json:"retiredBlocks,omitempty"`
	Conflicts         []Conflict     `json:"conflicts,omitempty"`
}

// WitnessRequest asks the controller for a witness of the listed sets.
type WitnessRequest struct {
	Nonce  string  `json:"nonce"`
	SetIDs []int32 `json:"setIDs,omitempty"`
}

// Witness answers the request with the same nonce. ClosedSetIDs are the
// requested sets that the read found out of Kamailio's candidates, with no
// admission in flight, so their counts are exact, and with no user agent of
// an ended call that may still send media. CounterFault says
// that Kamailio failed to count an admission, so no set is closed until it
// restarts.
type Witness struct {
	Nonce         string         `json:"nonce"`
	Source        string         `json:"source"`
	KamailioToken string         `json:"kamailioToken,omitempty"`
	ReadTime      string         `json:"readTime"`
	ClosedSetIDs  []int32        `json:"closedSetIDs,omitempty"`
	CounterFault  bool           `json:"counterFault,omitzero"`
	Counts        []WitnessCount `json:"counts,omitempty"`
	Unattributed  int64          `json:"unattributed"`
}

// The sources of a Witness, which the controller and the nodes are each
// started with.
const (
	WitnessSourceKamailio = "kamailio"
	WitnessSourceNone     = "none"
)

// WitnessCount is the number of dialogs of one (set, claim, epoch) by
// Kamailio dialog state: Accepted in state 1, Establishing in 2 and 3 and
// Established in 4. Dialogs is their sum, the only count of older writers.
// TerminalOutstanding are the ended dialogs that still owe evidence of
// their end: a late 2xx can take a deleted dialog back to state 3.
type WitnessCount struct {
	SetID               int32  `json:"setID"`
	ClaimUID            string `json:"claimUID"`
	Epoch               string `json:"epoch"`
	Dialogs             int64  `json:"dialogs"`
	Accepted            int64  `json:"accepted,omitzero"`
	Establishing        int64  `json:"establishing,omitzero"`
	Established         int64  `json:"established,omitzero"`
	TerminalOutstanding int64  `json:"terminalOutstanding,omitzero"`
}

// RetiredBlock records that a block was retired; Clean says it was retired
// after a clean end, so its ports may be reused.
type RetiredBlock struct {
	Name  string `json:"name"`
	Clean bool   `json:"clean"`
}

// Conflict is appended by a node whose local state disagrees with the record.
type Conflict struct {
	NodeName    string `json:"nodeName"`
	MachineUUID string `json:"machineUUID"`
	BootNonce   string `json:"bootNonce"`
	Reason      string `json:"reason"`
	At          string `json:"at"`
}

// EndpointOwnershipList is a list of EndpointOwnership.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type EndpointOwnershipList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []EndpointOwnership `json:"items"`
}

// AddressPartition says which record's blocks may use which media ports of
// one (realm, advertisedIP). Its name is <realm>.<advertisedIP>.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type AddressPartition struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec AddressPartitionSpec `json:"spec"`
}

// AddressPartitionSpec is written by the administrator. Ranges only grows,
// and no two ranges in effect, those not retired, overlap.
type AddressPartitionSpec struct {
	Realm        string         `json:"realm"`
	AdvertisedIP string         `json:"advertisedIP"`
	Ranges       []AddressRange `json:"ranges"`
}

// AddressRange gives the media ports First to Last to the blocks of the
// EndpointOwnership Record. RevocationRef names the evidence that the
// ingress no longer forwards the ports to a record that had them before.
type AddressRange struct {
	First         int64  `json:"first"`
	Last          int64  `json:"last"`
	Record        string `json:"record"`
	RevocationRef string `json:"revocationRef,omitempty"`
	Retired       bool   `json:"retired,omitzero"`
}

// AddressPartitionList is a list of AddressPartition.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type AddressPartitionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []AddressPartition `json:"items"`
}

// RelayEpoch is one start of a relay on a block, created by the node when
// it grants the epoch. Its name comes from RelayEpochName.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type RelayEpoch struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec   RelayEpochSpec   `json:"spec"`
	Status RelayEpochStatus `json:"status,omitzero"`
}

// RelayEpochSpec never changes, except Drain, which the controller writes.
type RelayEpochSpec struct {
	Node        string `json:"node"`
	Block       string `json:"block"`
	ClaimUID    string `json:"claimUID"`
	PodUID      string `json:"podUID"`
	Epoch       string `json:"epoch"`
	SetID       int32  `json:"setID"`
	Incarnation int64  `json:"incarnation"`
	Drain       Drain  `json:"drain,omitzero"`
}

// Drain asks the relay to drain by Deadline.
type Drain struct {
	Requested bool   `json:"requested,omitzero"`
	Deadline  string `json:"deadline,omitempty"`
	Force     bool   `json:"force,omitzero"`
}

// RelayEpochStatus holds what the node of the spec reports and what
// Kamailio's executor reads of the epoch.
type RelayEpochStatus struct {
	Node     RelayNodeStatus     `json:"node,omitzero"`
	Kamailio RelayKamailioStatus `json:"kamailio,omitzero"`
}

// RelayKamailioStatus is the executor's view of the epoch: whether its set
// is registered, Kamailio's lifecycle token, the number of the epoch's
// dialogs at Kamailio's SnapshotTime, and the answer to the node's evidence
// request. Candidate says that the set may have been a candidate without a
// registration, so that calls may exist.
type RelayKamailioStatus struct {
	Registered   bool             `json:"registered,omitzero"`
	Candidate    bool             `json:"candidate,omitzero"`
	Token        string           `json:"token,omitempty"`
	Dialogs      int64            `json:"dialogs,omitzero"`
	SnapshotTime string           `json:"snapshotTime,omitempty"`
	Evidence     CleaningEvidence `json:"evidence,omitzero"`
}

// CleaningEvidence answers status.node.evidenceRequest with its Nonce.
// FirstToken is the token of the set's first registration; ReadTime is
// Kamailio's system clock at the read, and RemainingWaitMillis what is
// left of the wait of the time rule. TokenStable says the token was the
// same before and after the read, Untrusted that the answer must not be
// used, and OutOfCandidates that the set had left the candidates and its
// member was disabled for good. Profiles and Unterminated count the
// epoch's profile entries and the dialogs without evidence of their end.
// DBLoaded is always false: Kamailio does not say whether it loaded its
// database in full, and nothing reads the field.
type CleaningEvidence struct {
	Nonce               string `json:"nonce"`
	FirstToken          string `json:"firstToken,omitempty"`
	ReadTime            string `json:"readTime"`
	RemainingWaitMillis int64  `json:"remainingWaitMillis"`
	TokenStable         bool   `json:"tokenStable"`
	DBLoaded            bool   `json:"dbLoaded"`
	Untrusted           bool   `json:"untrusted"`
	OutOfCandidates     bool   `json:"outOfCandidates"`
	Profiles            int64  `json:"profiles"`
	Unterminated        int64  `json:"unterminated"`
}

// RelayNodeStatus is the node's view of the epoch. Phase only moves forward.
type RelayNodeStatus struct {
	Phase           string   `json:"phase"`
	EndReason       string   `json:"endReason,omitempty"`
	OpenCallIDs     []string `json:"openCallIDs,omitempty"`
	EvidenceRequest string   `json:"evidenceRequest,omitempty"`
}

// RelayEpochList is a list of RelayEpoch.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type RelayEpochList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []RelayEpoch `json:"items"`
}

// BlockQuarantine records one quarantine of a block. The node creates it
// and nothing changes it. Its name comes from BlockQuarantineName.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type BlockQuarantine struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec BlockQuarantineSpec `json:"spec"`
}

// BlockQuarantineSpec is the cause of the quarantine and the block's state.
type BlockQuarantineSpec struct {
	Node        string   `json:"node"`
	Block       string   `json:"block"`
	EventID     string   `json:"eventID"`
	Reason      string   `json:"reason"`
	Epochs      []string `json:"epochs,omitempty"`
	OpenCallIDs []string `json:"openCallIDs,omitempty"`
	BlockState  string   `json:"blockState"`
	ObservedAt  string   `json:"observedAt"`
}

// BlockQuarantineList is a list of BlockQuarantine.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type BlockQuarantineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []BlockQuarantine `json:"items"`
}

// HolderRelease asks the dra-voip-node of spec.node to clear a claim that
// holds a block, or whose grant of it has no known outcome, when kubelet
// will never unprepare it. An administrator creates it, and its spec never
// changes. dra-voip-plan names it with HolderReleaseName.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type HolderRelease struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec   HolderReleaseSpec   `json:"spec"`
	Status HolderReleaseStatus `json:"status,omitzero"`
}

// HolderReleaseSpec names the block and the claim to clear from it.
type HolderReleaseSpec struct {
	Node     string `json:"node"`
	Block    string `json:"block"`
	ClaimUID string `json:"claimUID"`
}

// HolderReleaseStatus is written by the dra-voip-node of spec.node: Result
// is Cleared or Refused, and Reason says why.
type HolderReleaseStatus struct {
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
}

// HolderReleaseList is a list of HolderRelease.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type HolderReleaseList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []HolderRelease `json:"items"`
}

// ControlTerm is the term of the voip-controller that may command one
// Kamailio instance. voip-controller adds 1 to the term when it becomes
// leader, and the instance's executor acknowledges it in the status.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ControlTerm struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec   ControlTermSpec   `json:"spec"`
	Status ControlTermStatus `json:"status,omitzero"`
}

// ControlTermSpec holds the term, which never goes down, and an
// administrator's request to recover the executor.
type ControlTermSpec struct {
	Term     int64    `json:"term"`
	Recovery Recovery `json:"recovery,omitzero"`
}

// Recovery asks voip-controller to raise the term above Term, the term the
// administrator saw, so that the executor leaves the closed state it keeps
// after its record was lost or the ControlTerm was behind the committed
// term. The executor refuses a request whose UID is not the ControlTerm's.
// UID is optional so that a ControlTerm whose stored request has none can
// still be updated. Nonce tells one request from another. The executor
// refuses a request with the nonce that Recovery had when the executor
// closed Kamailio.
type Recovery struct {
	UID   string `json:"uid,omitempty"`
	Term  int64  `json:"term"`
	Nonce string `json:"nonce"`
}

// ControlTermStatus is written by the executor. Admission is whether its
// Kamailio admits new calls: Open, Closed, ClosedUnconfirmed when the
// executor could not confirm that it closed it, or Unknown when the last
// read of Kamailio's incarnation in a tick failed, three ticks in a row or
// for 10 s, until the executor can tell again; AdmissionReason says why.
// CommittedTerm is the term the executor committed to, shown while it
// keeps Kamailio closed because the ControlTerm is behind it: the term is
// lower, or it is not higher and the ControlTerm is not the one the
// executor committed to or no longer has the fenceAck written for that
// term. Incarnation is the lifecycle token of the Kamailio the executor
// runs; while it is not the fenceAck's, the executor waits for
// voip-controller to fence it.
type ControlTermStatus struct {
	FenceAck        FenceAck `json:"fenceAck,omitzero"`
	Admission       string   `json:"admission,omitempty"`
	AdmissionReason string   `json:"admissionReason,omitempty"`
	CommittedTerm   int64    `json:"committedTerm,omitzero"`
	Incarnation     string   `json:"incarnation,omitempty"`
}

// FenceAck says that the executor committed to Term while Kamailio was
// at Incarnation, its lifecycle token.
type FenceAck struct {
	Term        int64  `json:"term"`
	Incarnation string `json:"incarnation"`
	Time        string `json:"time"`
}

// ControlTermList is a list of ControlTerm.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ControlTermList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []ControlTerm `json:"items"`
}

// SetAuthority is the wanted state of one Kamailio rtpengine set, which
// the executor applies. Its name is set-<setID>. dra-voip-plan writes
// SetID, Member and Disabled from the inventory; voip-controller writes the
// rest of the spec. Both raise Revision with every change of the spec.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type SetAuthority struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec   SetAuthoritySpec   `json:"spec"`
	Status SetAuthorityStatus `json:"status,omitzero"`
}

// SetAuthoritySpec is the set's wanted state. Member is the URL of the
// set's only member; Disabled retires the set for good. Available keeps
// the member enabled in Kamailio: it is false while the set has no relay,
// after the relay ended, and while the relay's node is lost. Candidate
// puts the set in Kamailio's candidates for the epoch of ClaimUID, and
// Drained records that the epoch left them.
type SetAuthoritySpec struct {
	SetID      int32  `json:"setID"`
	Member     string `json:"member"`
	Disabled   bool   `json:"disabled,omitzero"`
	Revision   int64  `json:"revision"`
	Term       int64  `json:"term,omitzero"`
	ClaimUID   string `json:"claimUID,omitempty"`
	Epoch      string `json:"epoch,omitempty"`
	Registered bool   `json:"registered,omitzero"`
	Available  bool   `json:"available,omitzero"`
	Candidate  bool   `json:"candidate,omitzero"`
	Drained    bool   `json:"drained,omitzero"`
	EndCalls   int64  `json:"endCalls,omitzero"`
}

// SetAuthorityStatus is written by the executor: the term and revision of
// its last apply, Kamailio's lifecycle token then, the read-back, and when.
// Only Matched says that Kamailio holds that revision; with Mismatched or
// Unknown it may not. Whether calls ended is EndCalls' to say.
type SetAuthorityStatus struct {
	Term        int64          `json:"term"`
	Revision    int64          `json:"revision"`
	Incarnation string         `json:"incarnation"`
	ReadBack    string         `json:"readBack"`
	Time        string         `json:"time"`
	EndCalls    EndCallsStatus `json:"endCalls,omitzero"`
}

// EndCallsStatus is how far the executor got with request EndCalls of
// spec.endCalls for the calls of Epoch: Result is InProgress, Done,
// Incomplete, Refused or Superseded, and Reason says why. Ended counts the
// calls read back as ended; Accepted, Establishing and Established those
// still up, as a witness counts them; Early those ended before an answer
// but still in Kamailio's table; CallerNotTold those whose caller got a
// 2xx but no BYE.
type EndCallsStatus struct {
	EndCalls      int64  `json:"endCalls"`
	Epoch         string `json:"epoch"`
	Result        string `json:"result"`
	Reason        string `json:"reason,omitempty"`
	Ended         int64  `json:"ended"`
	Accepted      int64  `json:"accepted"`
	Establishing  int64  `json:"establishing"`
	Established   int64  `json:"established"`
	Early         int64  `json:"early"`
	CallerNotTold int64  `json:"callerNotTold"`
	Time          string `json:"time"`
}

// SetAuthorityList is a list of SetAuthority.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type SetAuthorityList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []SetAuthority `json:"items"`
}

// RelayDrain is an administrator's request to drain a relay, or every
// relay on a node, which voip-controller carries out and reports on in
// the status. Deleting it does not cancel the drain.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type RelayDrain struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec   RelayDrainSpec   `json:"spec"`
	Status RelayDrainStatus `json:"status,omitzero"`
}

// RelayDrainSpec names the target and who asked. Each increment of
// EndCalls asks to end the remaining calls once more, and Force asks to
// stop the relay.
type RelayDrainSpec struct {
	Target    DrainTarget `json:"target"`
	Requester string      `json:"requester"`
	EndCalls  int64       `json:"endCalls,omitzero"`
	Force     bool        `json:"force,omitzero"`
}

// DrainTarget is either a relay Pod or a node.
type DrainTarget struct {
	Relay RelayRef `json:"relay,omitzero"`
	Node  string   `json:"node,omitempty"`
}

// RelayRef names a relay Pod with its UID, so that a new Pod of the same
// name is not the target.
type RelayRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
}

// RelayDrainStatus holds voip-controller's conditions: Accepted or
// Refused; CandidateRemoved, Draining and DeadlineReached while the relay
// drains; CallsEnded, which can still change after Completed; Completed
// once the relay ended; and NodeNotCordoned for a node's request.
// RelayNode is the node of the Pod that a relay's request names. Relays
// are those that spec.endCalls was meant for when it grew to EndCalls and,
// for a node's request, spec.force when Force was recorded.
type RelayDrainStatus struct {
	RelayNode  string             `json:"relayNode,omitempty"`
	EndCalls   int64              `json:"endCalls,omitzero"`
	Force      bool               `json:"force,omitzero"`
	Relays     []AskedRelay       `json:"relays,omitempty"`
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// AskedRelay names the RelayEpoch of a relay whose calls a request asked
// to end, and the spec.endCalls that its SetAuthority gets for it, or
// that a node's request asked to stop. In a node's request, Report is what
// the executor last reported of that end of calls.
type AskedRelay struct {
	RelayEpoch string         `json:"relayEpoch"`
	EndCalls   int64          `json:"endCalls,omitzero"`
	Force      bool           `json:"force,omitzero"`
	Report     EndCallsStatus `json:"report,omitzero"`
}

// RelayDrainList is a list of RelayDrain.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type RelayDrainList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []RelayDrain `json:"items"`
}

// Relay asks voip-controller for one relay Pod of the same name in its
// namespace. The Pod is created once: a name voip-controller admitted is
// never created again. A Pod that voip-controller aborts, as it did not
// start in time, is followed by one named <name>.<n>, n the number of
// aborts plus one. The spec never changes, and only voip-controller
// writes the status.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type Relay struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	Spec   RelaySpec   `json:"spec"`
	Status RelayStatus `json:"status,omitzero"`
}

// RelaySpec names the nodes the relay may run on; with none, any node.
type RelaySpec struct {
	NodeNames []string `json:"nodeNames,omitempty"`
}

// RelayStatus is the relay's Pod and claim as voip-controller saw them,
// the UIDs of the Pods it aborted, and why the relay stopped, if it did,
// in the condition RelayStopped.
type RelayStatus struct {
	PodUID         string             `json:"podUID,omitempty"`
	ClaimName      string             `json:"claimName,omitempty"`
	AbortedPodUIDs []string           `json:"abortedPodUIDs,omitempty"`
	Conditions     []metav1.Condition `json:"conditions,omitempty"`
}

// RelayStopped is the condition of a relay whose Pod ended or is gone.
const RelayStopped = "Stopped"

// RelayList is a list of Relay.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type RelayList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []Relay `json:"items"`
}
