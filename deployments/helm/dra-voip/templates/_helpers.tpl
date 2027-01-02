{{/* The namespace of every namespaced object of the release. */}}
{{- define "dra-voip.namespace" -}}
{{- if ne .Release.Namespace "dra-voip-system" -}}
{{- fail (printf "install dra-voip into namespace dra-voip-system, not %s" .Release.Namespace) -}}
{{- end -}}
{{- .Release.Namespace -}}
{{- end -}}

{{/* An image by digest: include "dra-voip.image" (list $ "node"). */}}
{{- define "dra-voip.image" -}}
{{- $name := index . 1 -}}
{{- $ref := index (index . 0).Values.images $name -}}
{{- if not (regexMatch "^[^@]+@sha256:[0-9a-f]{64}$" $ref) -}}
{{- fail (printf "images.%s must be NAME@sha256:<64 hex>, not %q" $name $ref) -}}
{{- end -}}
{{- $ref -}}
{{- end -}}

{{/* The --witness-source of dra-voip-node and voip-controller. */}}
{{- define "dra-voip.witnessSource" -}}
{{- $s := .Values.witness.source -}}
{{- if not (has $s (list "kamailio" "none")) -}}
{{- fail (printf "witness.source must be kamailio or none, not %q" $s) -}}
{{- end -}}
{{- $s -}}
{{- end -}}

{{/*
Fails unless a switch is a boolean or has no value: include
"dra-voip.checkBool" (list "kamailio.srtp" $v). An upgrade with
--reuse-values from a chart without the switch leaves it no value.
*/}}
{{- define "dra-voip.checkBool" -}}
{{- $v := index . 1 -}}
{{- if not (or (kindIs "bool" $v) (kindIs "invalid" $v)) -}}
{{- fail (printf "%s must be true or false, not the %s %q" (index . 0) (kindOf $v) (toString $v)) -}}
{{- end -}}
{{- end -}}

{{/*
The relays' protocol: relay.protocol, 1 or 2, which relay.image needs; 2
needs Kamailio's witness and no demo media. Without relay.image
voip-controller creates no relays, and relay.protocol stays empty.
*/}}
{{- define "dra-voip.relayProtocol" -}}
{{- $p := ternary "" (toString .Values.relay.protocol) (kindIs "invalid" .Values.relay.protocol) -}}
{{- include "dra-voip.checkBool" (list "relay.demoMedia" .Values.relay.demoMedia) -}}
{{- if not .Values.relay.image -}}
{{- if $p -}}
{{- fail (printf "relay.protocol %s needs relay.image: without it voip-controller creates no relays" $p) -}}
{{- end -}}
{{- else if not $p -}}
{{- fail "relay.image needs relay.protocol: 2 for relays that carry calls' media, or 1 for relays that carry none, or the demo's with relay.demoMedia" -}}
{{- else if not (has $p (list "1" "2")) -}}
{{- fail (printf "relay.protocol must be 1 or 2, not %q" $p) -}}
{{- else if and (eq $p "2") .Values.relay.demoMedia -}}
{{- fail "relay.protocol 2 sends ConfirmStart, which relay.demoMedia skips" -}}
{{- else if and (eq $p "2") (eq .Values.witness.source "none") -}}
{{- fail "relay.protocol 2 needs witness.source kamailio" -}}
{{- end -}}
{{- $p -}}
{{- end -}}

{{/* The namespace of the Kamailio Pod with witness source kamailio. */}}
{{- define "dra-voip.kamailioNamespace" -}}
{{- $ns := toString .Values.kamailio.namespace -}}
{{- if not (regexMatch "^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$" $ns) -}}
{{- fail (printf "kamailio.namespace: %q is not a namespace name" $ns) -}}
{{- else if or (eq $ns .Release.Namespace) (has $ns .Values.managedNamespaces) -}}
{{- fail (printf "kamailio.namespace: %s is the release's or a relay namespace" $ns) -}}
{{- end -}}
{{- $ns -}}
{{- end -}}

{{/* "true" with node.handover, "" without. */}}
{{- define "dra-voip.handover" -}}
{{- $v := .Values.node.handover | default false -}}
{{- if not (kindIs "bool" $v) -}}
{{- fail (printf "node.handover must be true or false, not %q" (toString $v)) -}}
{{- end -}}
{{- if $v -}}
true
{{- end -}}
{{- end -}}

{{/*
A whole number, or the default when it has no value, as after an upgrade
with --reuse-values from a chart without it: include "dra-voip.wholeNumber"
(list "relay.maxStarts" $v 3).
*/}}
{{- define "dra-voip.wholeNumber" -}}
{{- $v := index . 1 -}}
{{- if kindIs "invalid" $v -}}
{{- $v = index . 2 -}}
{{- end -}}
{{- /* A values file gives a number as float64, which toString prints as 1e+06. */ -}}
{{- if and (kindIs "float64" $v) (eq $v (float64 (int64 $v))) -}}
{{- $v = int64 $v -}}
{{- end -}}
{{- if not (regexMatch "^(0|[1-9][0-9]{0,8})$" (toString $v)) -}}
{{- fail (printf "%s must be a whole number from 0 to 999999999, not %q" (index . 0) (toString $v)) -}}
{{- end -}}
{{- $v -}}
{{- end -}}

{{/* A metrics port, "" for none: include "dra-voip.metricsPort" (list $ "node"). */}}
{{- define "dra-voip.metricsPort" -}}
{{- $name := index . 1 -}}
{{- $v := index (index . 0).Values $name -}}
{{- /* helm upgrade --reuse-values from a release before the key has none. */ -}}
{{- $p := toString (ternary $v.metricsPort 0 (hasKey $v "metricsPort")) -}}
{{- if not (regexMatch "^(0|[1-9][0-9]{0,4})$" $p) -}}
{{- fail (printf "%s.metricsPort must be a port or 0, not %q" $name $p) -}}
{{- else if gt (atoi $p) 65535 -}}
{{- fail (printf "%s.metricsPort must be a port or 0, not %s" $name $p) -}}
{{- else if ne $p "0" -}}
{{- $p -}}
{{- end -}}
{{- end -}}

{{/* Fails unless managedNamespaces are one or more distinct names, none the release's. */}}
{{- define "dra-voip.checkManagedNamespaces" -}}
{{- if not .Values.managedNamespaces -}}
{{- fail "managedNamespaces: list at least one namespace" -}}
{{- end -}}
{{- $seen := dict -}}
{{- range .Values.managedNamespaces -}}
{{- if not (regexMatch "^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$" .) -}}
{{- fail (printf "managedNamespaces: %q is not a namespace name" .) -}}
{{- else if eq . $.Release.Namespace -}}
{{- fail (printf "managedNamespaces: %s is the release's own namespace" .) -}}
{{- else if hasKey $seen . -}}
{{- fail (printf "managedNamespaces: %s is listed twice" .) -}}
{{- end -}}
{{- $_ := set $seen . true -}}
{{- end -}}
{{- end -}}

{{/*
Fails while a namespace that this upgrade takes out of managedNamespaces, by
the installed binding of relay-pods.dra.voip, has a Pod that has not ended.
A client-side dry run, the default of helm template, looks up nothing.
*/}}
{{- define "dra-voip.checkRemovedNamespaces" -}}
{{- $b := lookup "admissionregistration.k8s.io/v1" "ValidatingAdmissionPolicyBinding" "" "relay-pods.dra.voip" -}}
{{- range (dig "spec" "matchResources" "namespaceSelector" "matchExpressions" list $b) -}}
{{- range $ns := .values -}}
{{- if not (has $ns $.Values.managedNamespaces) -}}
{{- range (dig "items" list (lookup "v1" "Pod" $ns "")) -}}
{{- if not (has (dig "status" "phase" "" .) (list "Succeeded" "Failed")) -}}
{{- fail (printf "managedNamespaces: Pod %s/%s has not ended: drain the relays of %s and wait for their end, then take it out" $ns .metadata.name $ns) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/* CEL: the request comes from a member of adminGroup. */}}
{{- define "dra-voip.isAdmin" -}}
{{- $g := .Values.adminGroup -}}
{{- if not (regexMatch `^[^'\\\n\r]+$` (toString $g)) -}}
{{- fail (printf "adminGroup must be a group name without quotes or backslashes, not %q" $g) -}}
{{- end -}}
'{{ $g }}' in request.userInfo.groups
{{- end -}}

{{/* CEL: the request comes from dra-voip-node's ServiceAccount. */}}
{{- define "dra-voip.isNode" -}}
request.userInfo.username == 'system:serviceaccount:{{ include "dra-voip.namespace" . }}:dra-voip-node'
{{- end -}}

{{/* CEL: the request comes from the Kamailio executor's ServiceAccount, which only witness source kamailio has. */}}
{{- define "dra-voip.isExecutor" -}}
{{- if eq (include "dra-voip.witnessSource" .) "kamailio" -}}
request.userInfo.username == 'system:serviceaccount:{{ include "dra-voip.kamailioNamespace" . }}:voip-kamailio-executor'
{{- else -}}
false
{{- end -}}
{{- end -}}

{{/* helm upgrade --reuse-values from a release before relay.terminationGracePeriodSeconds has no key. */}}
{{- define "dra-voip.relayGrace" -}}
{{- $v := .Values.relay.terminationGracePeriodSeconds -}}
{{- if kindIs "invalid" $v -}}
{{- $v = 600 -}}
{{- end -}}
{{- if or (not (regexMatch "^[1-9][0-9]{1,5}$" (toString $v))) (lt (int $v) 60) -}}
{{- fail (printf "relay.terminationGracePeriodSeconds must be a number of seconds from 60 to 999999, not %q" (toString $v)) -}}
{{- end -}}
{{- int $v -}}
{{- end -}}

{{/* true if . has the form of a label's key, as the key of a taint and the name of an extended resource have. */}}
{{- define "dra-voip.isLabelKey" -}}
{{- regexMatch `^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$` . -}}
{{- end -}}

{{/* relay.tolerations as JSON, or nothing for none. */}}
{{- define "dra-voip.relayTolerations" -}}
{{- $fields := dict "key" `^"` "value" `^"` "operator" `^"(Exists|Equal|Lt|Gt)?"$`
  "effect" `^"(NoSchedule|PreferNoSchedule|NoExecute)?"$` "tolerationSeconds" "^-?[0-9]+$" -}}
{{- with .Values.relay.tolerations -}}
{{- if not (kindIs "slice" .) -}}
{{- fail (printf "relay.tolerations must be a list, not %s" (toJson .)) -}}
{{- end -}}
{{- range . -}}
{{- if not (kindIs "map" .) -}}
{{- fail (printf "relay.tolerations: %s is not a toleration" (toJson .)) -}}
{{- end -}}
{{- range $k, $v := . -}}
{{- if not (and (hasKey $fields $k) (or (kindIs "invalid" $v) (regexMatch (get $fields $k) (toJson $v)))) -}}
{{- fail (printf "relay.tolerations: a toleration cannot have %s: %s" $k (toJson $v)) -}}
{{- end -}}
{{- end -}}
{{- $exists := eq (default "Equal" .operator) "Exists" -}}
{{- if and $exists .value -}}
{{- fail (printf "relay.tolerations: %s has operator Exists, which takes no value" (toJson .)) -}}
{{- else if not (or $exists .key) -}}
{{- fail (printf "relay.tolerations: %s has no key, which needs operator Exists" (toJson .)) -}}
{{- else if not (or (kindIs "invalid" .tolerationSeconds) (eq (default "" .effect) "NoExecute")) -}}
{{- fail (printf "relay.tolerations: %s has tolerationSeconds, which needs effect NoExecute" (toJson .)) -}}
{{- else if and .key (ne (include "dra-voip.isLabelKey" .key) "true") -}}
{{- fail (printf "relay.tolerations: a taint cannot have the key %q" .key) -}}
{{- end -}}
{{- $value := default "" .value -}}
{{- if has .operator (list "Lt" "Gt") -}}
{{- if ne $value (int64 $value | toString) -}}
{{- fail (printf "relay.tolerations: operator %s needs a whole number, not %q" .operator $value) -}}
{{- end -}}
{{- else if not (regexMatch `^([A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?)?$` $value) -}}
{{- fail (printf "relay.tolerations: a taint cannot have the value %q" $value) -}}
{{- end -}}
{{- end -}}
{{- toJson . -}}
{{- end -}}
{{- end -}}

{{/* relay.resources as JSON, or nothing for none. */}}
{{- define "dra-voip.relayResources" -}}
{{- $units := dict "" 1 "n" 1e-9 "u" 1e-6 "m" 1e-3 "k" 1e3 "M" 1e6 "G" 1e9 "T" 1e12 "P" 1e15 "E" 1e18
  "Ki" 1024 "Mi" 1048576 "Gi" 1073741824 "Ti" 1099511627776 "Pi" 1125899906842624 "Ei" 1152921504606846976 -}}
{{- $quantity := `([0-9]+\.?[0-9]*|\.[0-9]+)([eE][-+]?[0-9]+|[numk]|[KMGTPE]i|[MGTPE])?` -}}
{{- with .Values.relay.resources -}}
{{- if or (not (kindIs "map" .)) (without (keys .) "requests" "limits") -}}
{{- fail (printf "relay.resources takes only requests and limits, not %s" (toJson .)) -}}
{{- end -}}
{{- $requests := dict -}}
{{- $limits := dict -}}
{{- range $kind := list "requests" "limits" -}}
{{- $amounts := index $.Values.relay.resources $kind | default dict -}}
{{- if not (kindIs "map" $amounts) -}}
{{- fail (printf "relay.resources.%s must name resources, not %s" $kind (toJson $amounts)) -}}
{{- end -}}
{{- range $name, $v := $amounts -}}
{{- $swap := and (eq $name "swap") (eq $kind "limits") -}}
{{- $extended := and (contains "/" $name) (eq (include "dra-voip.isLabelKey" $name) "true") (not (hasPrefix "hugepages-" $name))
  (or (not (hasPrefix "requests." $name)) (contains "kubernetes.io/" $name)) -}}
{{- if not (or $swap $extended (regexMatch (printf "^(cpu|memory|ephemeral-storage|hugepages-%s)$" $quantity) $name)) -}}
{{- fail (printf "relay.resources.%s: a container has no resource %s, only such as cpu and memory" $kind $name) -}}
{{- end -}}
{{- $q := toString $v -}}
{{- if not (regexMatch (printf `^\+?%s$` $quantity) $q) -}}
{{- fail (printf "relay.resources.%s.%s must be a quantity such as 500m or 128Mi, not %q" $kind $name $q) -}}
{{- end -}}
{{- $unit := regexFind "([numkMGTPE]|[KMGTPE]i)$" $q -}}
{{- $n := mulf (trimSuffix $unit $q | float64) (get $units $unit) -}}
{{- if and $extended (not (contains "kubernetes.io/" $name)) (ne (floor $n) $n) -}}
{{- fail (printf "relay.resources.%s.%s must be a whole number, not %q" $kind $name $q) -}}
{{- end -}}
{{- if eq $kind "requests" -}}
{{- $_ := set $requests $name (dict "text" $q "n" $n) -}}
{{- else if gt (dig $name "n" 0.0 $requests) $n -}}
{{- fail (printf "relay.resources: requests.%s %s is above limits.%s %s" $name (get $requests $name).text $name $q) -}}
{{- else -}}
{{- $_ := set $limits $name $n -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $name, $r := $requests -}}
{{- $overcommit := or (not (regexMatch "^hugepages-|/" $name)) (contains "kubernetes.io/" $name) -}}
{{- if not (or $overcommit (and (hasKey $limits $name) (eq $r.n (get $limits $name)))) -}}
{{- fail (printf "relay.resources: requests.%s %s needs a limit equal to it" $name $r.text) -}}
{{- end -}}
{{- end -}}
{{- toJson . -}}
{{- end -}}
{{- end -}}

{{/* kamailio.callLimitSeconds, or nothing for g2.cfg's own limit. */}}
{{- define "dra-voip.callLimit" -}}
{{- $v := .Values.kamailio.callLimitSeconds -}}
{{- if not (kindIs "invalid" $v) -}}
{{- if or (not (regexMatch "^[1-9][0-9]{1,4}$" (toString $v))) (lt (int $v) 60) (gt (int $v) 14400) -}}
{{- fail (printf "kamailio.callLimitSeconds must be a number of seconds from 60 to 14400, not %q" (toString $v)) -}}
{{- end -}}
{{- int $v -}}
{{- end -}}
{{- end -}}

{{/*
Fails for a line of a UA list that keeps Kamailio from starting. Kamailio takes
any digits, or none, around three dots for an IPv4 address, so 192.0.2.9 without a
group is group 192 and address .0.2.9 to it.
*/}}
{{- define "dra-voip.checkUALines" -}}
{{- $mask := `^[ \t]*[0-9]+([ \t]+[0-9]*)?(\.[0-9]*){3}[ \t]+0*(3[3-9]|[4-9][0-9]|[1-9][0-9]{2,8})([^0-9]|$)` -}}
{{- range splitList "\n" . -}}
{{- if regexMatch `^[ \t]*[0-9]+[ \t\r]*(#|$)` . -}}
{{- fail (printf "kamailio.uaList: %q has no address after the group" .) -}}
{{- else if regexMatch $mask . -}}
{{- fail (printf "kamailio.uaList: %q has a mask above 32" .) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Fails unless every line of a UA list with tags is well formed and Kamailio finds
the tag of each proxy. Kamailio looks in group 1 before group 2, and in each at
lines for an address before networks.
*/}}
{{- define "dra-voip.checkUAList" -}}
{{- $octet := "(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])" -}}
{{- $form := printf `^[12]\s+(%s\.){3}%s(\s+(3[0-2]|[12][0-9]|[1-9])(\s+(0|[1-9][0-9]{0,4}))?)?(\s+(ua|proxy))?$` $octet $octet -}}
{{- $proxies := list -}}
{{- $uas := list -}}
{{- $own := dict -}}
{{- $every := list -}}
{{- range $text := splitList "\n" . -}}
{{- $l := trim (regexReplaceAll "#.*" $text "") -}}
{{- if $l -}}
{{- $n := regexFindAll "[0-9.]+" $l -1 -}}
{{- $n = concat $n (slice (list "" "" "32" "0") (min 4 (len $n))) -}}
{{- if or (not (regexMatch $form $l)) (gt (atoi (index $n 3)) 65535) -}}
{{- fail (printf "kamailio.uaList: %q must be a group, 1 or 2, an IPv4 address, then a mask from 1 to 32, a port and the tag ua or proxy if any, with no leading zeros" $text) -}}
{{- end -}}
{{- $ip := 0 -}}
{{- range splitList "." (index $n 1) -}}{{- $ip = add (mul $ip 256) (atoi .) -}}{{- end -}}
{{- $size := 1 -}}
{{- range until (sub 32 (atoi (index $n 2)) | int) -}}{{- $size = mul $size 2 -}}{{- end -}}
{{- $line := dict "text" $text "group" (index $n 0) "address" (index $n 1) "ip" $ip "size" $size "port" (index $n 3) -}}
{{- if and (eq $line.group "2") (eq $line.port "0") -}}
{{- $every = append $every $line -}}
{{- end -}}
{{- if hasSuffix "proxy" $l -}}
{{- $proxies = append $proxies $line -}}
{{- $_ := set $own (join " " $n) true -}}
{{- /* Kamailio uses no line of group 2 for one port. */ -}}
{{- else if or (eq $line.group "1") (eq $line.port "0") -}}
{{- $uas = append $uas $line -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $u := $uas -}}
{{- range $p := $proxies -}}
{{- $size := max $u.size $p.size -}}
{{- /* A network line names no single user agent, so its port does not matter. */ -}}
{{- $clash := or (gt $u.size 1) (eq $u.port $p.port) (eq $u.port "0") (eq $p.port "0") -}}
{{- if lt $u.size $p.size -}}
{{- /* A user agent in a network of proxies, but group 2 must not widen one port to all. */ -}}
{{- $clash = and (eq $u.group "2") (eq $p.group "1") (ne $p.port "0") -}}
{{- if and (not $clash) (gt $u.size 1) (eq (div $u.ip $size) (div $p.ip $size)) -}}
{{- fail (printf "kamailio.uaList: the network of %q is inside that of %q: give each user agent in it a line with mask 32 instead" $u.text $p.text) -}}
{{- end -}}
{{- end -}}
{{- if and $clash (eq (div $u.ip $size) (div $p.ip $size)) -}}
{{- $want := printf "%s %s 32 0" $u.group $p.address -}}
{{- if or (le $u.size $p.size) (gt $p.size 1) -}}
{{- fail (printf "kamailio.uaList: %q needs the tag proxy too, as %q has it" $u.text $p.text) -}}
{{- else if not (hasKey $own $want) -}}
{{- fail (printf "kamailio.uaList: the network of %q has the address of %q: add the line %q" $u.text $p.text (print $want " proxy")) -}}
{{- end -}}
{{- end -}}
{{- /* An address in group 2 is known without its port, so its ports must not differ on the tag. */ -}}
{{- if and (eq $p.group "1") (eq $u.size 1) (ne $u.port "0") (ne $u.port $p.port) (eq (div $u.ip $p.size) (div $p.ip $p.size)) -}}
{{- range $e := $every -}}
{{- if eq (div $u.ip $e.size) (div $e.ip $e.size) -}}
{{- fail (printf "kamailio.uaList: %q needs the tag proxy too, as %q has it and %q is for every port" $u.text $p.text $e.text) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/* CEL: the request comes from voip-controller's ServiceAccount. */}}
{{- define "dra-voip.isCtl" -}}
request.userInfo.username == 'system:serviceaccount:{{ include "dra-voip.namespace" . }}:voip-controller'
{{- end -}}

{{/*
CEL: the containers of relay, then relayContainers, as a list of [[image],
command, args, readinessProbe, ["init"] or []]; Kubernetes' CEL takes no map
literal whose values have two types.
*/}}
{{- define "dra-voip.relayContainers" -}}
{{- $entries := .Values.relayContainers -}}
{{- with .Values.relay.image -}}
{{- $bin := "/opt/voip-relay/voip-relay" -}}
{{- $run := list $bin "run" -}}
{{- if $.Values.relay.demoMedia -}}
{{- $run = append $run "--demo-media" -}}
{{- end -}}
{{- if eq (include "dra-voip.relayProtocol" $) "2" -}}
{{- $run = append $run "--protocol=2" -}}
{{- $run = append $run (print "--termination-grace-period=" (include "dra-voip.relayGrace" $)) -}}
{{- end -}}
{{- with $.Values.relay.acceptRTPengineVersion -}}
{{- $run = append $run (printf "--accept-rtpengine-version=%s" .) -}}
{{- end -}}
{{- $entries = concat (list (dict "image" . "command" (list "voip-relay" "install" $bin) "init" true)
  (dict "image" $.Values.relay.rtpengineImage "command" $run "readinessProbe" (list $bin "probe"))) $entries -}}
{{- end -}}
{{- if not $entries -}}
{{- fail "relayContainers: list what the relay Pods' containers may run, or set relay.image" -}}
{{- end -}}
{{- $out := list -}}
{{- range $entries -}}
{{- if not (regexMatch "^[^@]+@sha256:[0-9a-f]{64}$" (toString .image)) -}}
{{- fail (printf "relayContainers: image must be NAME@sha256:<64 hex>, not %q" (toString .image)) -}}
{{- else if not .command -}}
{{- fail (printf "relayContainers: %s has no command" .image) -}}
{{- end -}}
{{- include "dra-voip.checkBool" (list (print "relayContainers: init of " .image) .init) -}}
{{- $init := list -}}
{{- if .init -}}
{{- $init = list "init" -}}
{{- end -}}
{{- $out = append $out (list (list .image) .command (default list .args) (default list .readinessProbe) $init) -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{/*
The hash of the policies a relay Pod's create must pass; resourceclaims
holds the one on extended resources. voip-controller writes it into the
ledger with each name it admits, and relay-ledger takes a new name only
with the hash of this release.
*/}}
{{- define "dra-voip.relayRules" -}}
{{- $dir := .Template.BasePath -}}
{{- $files := list "vap-relay-images.yaml" "vap-relay-pods.yaml" "vap-resourceclaims.yaml" -}}
{{- $out := list -}}
{{- range $files -}}
{{- $out = append $out (include (print $dir "/" .) $) -}}
{{- end -}}
{{- toJson $out | sha256sum -}}
{{- end -}}

{{/*
A regular expression for a DeviceClass selector that starts with
device.driver == "<driver>", then has only && terms: no | or ? outside
parentheses, and parentheses four deep at most. The argument is a pattern
for the driver, "" for any.
*/}}
{{- define "dra-voip.driverFirst" -}}
{{- $s := "[[:space:]]*" -}}
{{- $n := . | default "[a-z0-9]([-a-z0-9.]*[a-z0-9])?" -}}
{{- $str := `'[^']*'|"[^"]*"` -}}
{{- $g := "" -}}
{{- range until 4 -}}
{{- $g = printf `|[(]([^()'"]|%s%s)*[)]` $str $g -}}
{{- end -}}
{{- printf `^%sdevice[.]driver%s==%s("%s"|'%s')%s(&&([^()'"|?]|%s%s)*)?$` $s $s $s $n $n $s $str $g -}}
{{- end -}}
