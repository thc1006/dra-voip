# DRA VoIP

[English](README.md)

DRA VoIP 是給 VoIP 用的 Kubernetes [Dynamic Resource Allocation](https://kubernetes.io/docs/concepts/resource-management/dynamic-resource-allocation/)（DRA）driver。每個 [RTPengine](https://github.com/sipwise/rtpengine) relay Pod 各申請一組固定的 IP 位址與 UDP 埠區塊，SIP proxy [Kamailio](https://github.com/kamailio/kamailio) 讓每通電話留在它的 relay 上。電信領域常用 DRA 指 Diameter Routing Agent，這裡指的是 Kubernetes 的功能。

DRA driver 是 [dra-voip-node](cmd/dra-voip-node)，它發布節點上的區塊，並替 relay Pod 準備好區塊。[voip-controller](cmd/voip-controller) 回應各節點的 witness 請求。[voip-relay](cmd/voip-relay) 在每個 relay Pod 裡執行，向 dra-voip-node 申請啟動 relay 的授權。[Helm chart](deployments/helm/dra-voip) 會安裝 dra-voip-node 和 voip-controller。`make demo` 會在 kind 叢集上跑起這些元件，並讓一通電話經過一個由 DRA 分配區塊的 relay。

這個 repo 另外有一個不經過 DRA 的[媒體測試](test/media)：在 rootless podman 容器裡，讓兩個 SIP user agent（pjsua）透過 Kamailio 和 RTPengine 打一通電話。[驗收表](docs/acceptance.md)記錄每個驗收案例的判定結果。

## 設計

Media relay 會把自己的 IP 位址和埠寫進通話的 SDP，通話兩端再把 RTP 送到那裡。所以進行中的通話，要靠這組位址和埠一直不變。Kamailio 也必須把同一通電話的每個控制命令，送到負責這通電話的 relay。

一個端點區塊包含 RTPengine 在某個節點上綁定的 IP 位址、寫進 SDP 的 IP 位址、一段媒體用的 UDP 埠範圍，以及一個接收 Kamailio 控制命令的 UDP 埠。這些區塊在 ResourceSlice 裡發布成 device，每個 relay Pod 各申請一個。Kubernetes 會挑一個空閒區塊，把 Pod 排到該區塊所在的節點。沒有空閒區塊時，Pod 就停在 Pending。節點上的 DRA driver 把區塊當成設定交給 RTPengine。運作中的 relay 會一直保有自己的區塊，所以新增 relay 時，正在處理通話的 relay 位址和埠都不會變。

下面兩張圖是 relay Pod 取得區塊的步驟：第 1 到 3 步分配區塊，第 4 到 7 步在該區塊所在的節點上啟動 relay。

<img src="docs/diagrams/block-path.zh-TW.svg" width="760" alt="dra-voip-node 發布所在節點的區塊，voip-controller 建立 relay Pod；kube-scheduler 把其中一個區塊分配給 Pod 的 claim，並把 Pod 綁定到該區塊所在的節點。">

[Mermaid 原始檔](docs/diagrams/block-path.zh-TW.mmd)

<img src="docs/diagrams/block-path-node.zh-TW.svg" width="824" alt="kubelet 呼叫 dra-voip-node 的 NodePrepareResources，再啟動 relay Pod；voip-relay 向 dra-voip-node 送出 AuthorizeStart，展示裡 SIP user agent 再把 RTP 送到 relay。">

[Mermaid 原始檔](docs/diagrams/block-path-node.zh-TW.mmd)

依 main 的 680a25387 繪製。實線是請求，標出送出的方式：[API] 是 Kubernetes API，另有 [gRPC]、[CRI]（container runtime interface）和 [unix socket]。虛線是 RTP 媒體。第 1、2 步沒有先後之分。圖上省略了 kube-controller-manager，也省略了各程式寫入的紀錄，紀錄列在下表。

1. dra-voip-node（DaemonSet）把所在節點的區塊，在 ResourceSlice 裡發布成 device。不是空閒的區塊帶有 taint，而 claim 不容忍這個 taint。
2. voip-controller（Deployment）依各個受管 namespace 裡的 `Relay` 物件，建立每個物件要的 relay Pod。kube-controller-manager 再依 `relay-endpoint` template 替 Pod 建立 ResourceClaim，申請一個區塊。
3. kube-scheduler 讀取 ResourceSlice，把一個空閒區塊分配給這個 claim，並把 Pod 綁定到該區塊所在的節點。沒有空閒區塊時，Pod 就停在 Pending。
4. 該節點上的 kubelet 呼叫 dra-voip-node 的 Prepare，也就是 gRPC 呼叫 NodePrepareResources，由它授予區塊、寫入 `endpoint.json`，並在一個目錄裡開啟 `node.sock`；Pod 在 `/etc/dra-voip` 以唯讀方式看到這個目錄。
5. kubelet 透過 container runtime 啟動 Pod。
6. voip-relay 經由 unix socket `node.sock` 送出 AuthorizeStart，執行期間一直保持這條連線。
7. 在展示裡，voip-relay 會啟動 RTPengine，把 NG 命令轉送給它，SIP user agent（pjsua）再把 RTP 送到區塊的位址。

| 紀錄 | 誰寫入 |
|---|---|
| EndpointOwnership | dra-voip-plan 建立它並寫入 spec。dra-voip-node 寫入 status 並送出 witness 請求；witness 來源設為 `none` 時（`make demo-handover` 就是這樣設定），由 voip-controller 回應。 |
| RelayEpoch | dra-voip-node 每次授權啟動就建立一個，寫入它的 phase，並刪除舊的。 |
| BlockQuarantine | dra-voip-node 每次 quarantine 就建立一個。 |

要排空某個 relay 時，Kamailio 先停止把新通話送給它。最後一通電話結束後才刪除 Pod，確認清理完成後，區塊才能再分配。

下面四張圖是 main 上區塊會經過的狀態：循環、quarantine，以及退役。

<img src="docs/diagrams/block-states.zh-TW.svg" width="494" alt="區塊從 Available 依序經過 Prepared、Starting、Serving、Draining、Cleaning 和 Cooling，再回到 Available；Unprepare 讓 Prepared 直接進入 Cleaning，relay 結束讓 Starting 直接進入 Cleaning，ReportDrainComplete 之後 relay 結束則讓 Draining 進入 Cleaning。">

循環。Prepare 讓區塊從 Available 變成 Prepared，relay 的 AuthorizeStart 讓它變成 Starting。protocol 2 的 relay 接著送出 ConfirmStart，區塊變成 Serving；relay 開始排空時送出 ReportDraining，區塊變成 Draining。ReportDraining 遺失時，ReportDrainComplete 有同樣的效果。Unprepare 在任何啟動之前就來、Starting 的區塊的 relay 在同一次開機內結束，或 Draining 的區塊的 relay 在 ReportDrainComplete 之後結束而且它的 journal 與回報相符，區塊就會進入 Cleaning。埠上已沒有 socket 時進入 Cooling；啟動已經確認的區塊，還要媒體計數器先靜止 10 秒。30 秒內沒有收到封包、也沒有持有者，就回到 Available；如果它的 relay 已準備好註冊卻沒有註冊過，還要等 RelayEpoch 寫明 relay 已結束。區塊第一次存進本機狀態時是 Available。

[Mermaid 原始檔](docs/diagrams/block-states.zh-TW.mmd)

<img src="docs/diagrams/block-states-quarantine-held.zh-TW.svg" width="717" alt="啟動時重開機會讓 Prepared 的區塊進入 quarantine，前一次開機的 relay 結束會讓 Starting 的區塊進入 quarantine；Serving 和 Draining 的區塊在 relay 於 ReportDrainComplete 之前結束、或排空被強制時進入 quarantine，Draining 的區塊在 ReportDrainComplete 互相矛盾時也會。圖說列出這些狀態各自適用的其他原因。">

relay 持有區塊時的 quarantine。啟動時重開機，會讓 Prepared 的區塊進入 quarantine；前一次開機的 relay 已結束，會讓 Starting 的區塊進入 quarantine。Serving 或 Draining 的區塊，在 relay 於 ReportDrainComplete 之前結束、或被強制排空時進入 quarantine。Draining 的區塊在收到第二份不同的 ReportDrainComplete，或 relay 的 journal 與第一份回報互相矛盾時，也會進入 quarantine。這四個狀態還有五種共同的原因：紀錄寫的是另一台機器、本機狀態不可信、witness 出現這個狀態沒預期的 Kamailio dialog、外來的 socket 佔用區塊的埠，以及同一個 claim 被兩個 Pod 使用。

[Mermaid 原始檔](docs/diagrams/block-states-quarantine-held.zh-TW.mmd)

<img src="docs/diagrams/block-states-quarantine-unheld.zh-TW.svg" width="491" alt="轉移或本機狀態遺失時，區塊一開始就是 Quarantined；Cleaning 的區塊在超過 120 秒、出現 socket（在 gate 埠上的要已授權才算）、計數器移動，或 Kamailio 的證據不可信時進入 quarantine，Cooling 的區塊則在收到封包、計數器重設、出現 socket，或 Kamailio 的證據不可信時進入。圖說列出 Available 也適用的原因。">

沒有 relay 持有區塊時的 quarantine。轉移到這台機器之後，或本機狀態遺失了區塊的紀錄，區塊一開始就是 Quarantined。Cleaning 的區塊在超過 120 秒、埠上出現 socket（從未授權過的區塊，gate 埠上可以還有 socket）、靜止期間媒體計數器移動，或 Kamailio 的清理證據不可信時進入 quarantine。Cooling 的區塊在收到封包、計數器重設、埠上出現 socket，或它的 relay 已準備好註冊，而且 RelayEpoch 有 `status.kamailio.candidate` 時進入 quarantine。Available 的區塊在紀錄寫的是另一台機器、本機狀態不可信，或 witness 出現這個狀態沒預期的 Kamailio dialog 時進入 quarantine；Cleaning 和 Cooling 的區塊同樣如此，而且在同一個 claim 被兩個 Pod 使用時也會。

[Mermaid 原始檔](docs/diagrams/block-states-quarantine-unheld.zh-TW.mmd)

<img src="docs/diagrams/block-states-retirement.zh-TW.svg" width="645" alt="spec 讓區塊退役後，區塊會從 Available 進入 Retired，從 Cooling 在冷卻 30 秒後進入 Retired，從 Quarantined 在沒有 relay 執行後進入 Retired；新增在 spec 讓它退役之後才完成的區塊，一開始就是 Retired。">

退役。spec 標記退役的區塊，會從 Available 進入 Retired，從 Cooling 在冷卻 30 秒後進入 Retired，從 Quarantined 在沒有 relay 執行後進入 Retired。每一種情況下，只要這個區塊還有 intent 沒結束，也就是節點已開始但還沒完成的狀態變更，就先等著。區塊一開始就是 Retired 只有一種少見的情況：記錄已經接受新增，但節點沒收到回覆，節點完成新增時 spec 已讓區塊退役。

[Mermaid 原始檔](docs/diagrams/block-states-retirement.zh-TW.mmd)

每個區塊各自轉換狀態，圖上每條箭頭都由 dra-voip-node 執行。每張圖只畫它的狀態各自的原因，好幾個狀態共有的原因寫在圖說裡。只有使用 protocol 2 的 relay（以 `voip-relay run --protocol=2` 啟動）才會送出 ConfirmStart、ReportDraining 和 ReportDrainComplete。voip-controller 建立的 relay Pod 預設使用 protocol 1，除非它以 `--relay-protocol=2` 執行；使用 protocol 1 的 relay，區塊會一直停在 Starting，直到 relay 結束。Retired 是唯一的終點狀態。

## 範圍與前提

DRA VoIP 在節點上已有的 IPv4 位址上分配 UDP 埠區塊。inventory 裡的每個區塊寫明 RTPengine 綁定的 `localIP`，以及寫進 SDP 的 `advertisedIP`。節點在一對一、不改埠號的 NAT 後面時，兩者可以不同；NAT 的設定不在本專案的範圍內。[dra-voip-plan](cmd/dra-voip-plan) 會拒絕 IPv6 位址；區塊的 `localIP` 不在節點任何網路介面上時，dra-voip-node 不會發布它。

請求的 From 或 To tag 不是 RFC 3261 的 token，或 Call-ID 含有空白、`=` 或 NUL byte 時，Kamailio 回 400。回應 INVITE 的 2xx 違反同一規則時，會收到 500。

預設設定下，通話的 offer 不在 v0.1 profile 內時，Kamailio 回 488。offer 必須只有一個 IPv4 的 audio 串流，走 RTP/AVP，格式是 PCMU、PCMA 或兩者，後面可以再帶一個 telephone-event/8000，用來傳 RFC 4733 的 DTMF，relay 原樣轉送。其他格式、第二個 telephone-event、其他取樣率的 telephone-event，以及 ICE（a=candidate 或任何 `a=ice-` 屬性）、SDES、rtcp-mux 都回 488，所以 UA 要關掉 ICE。offer 的 SDP、Call-ID 與 From tag 合計超過 685 bytes 時也回 488，re-INVITE 再加 To tag 的上限是 676 bytes：relay 的 gate 只收 1117 bytes 以內的 NG 請求，其餘空間由 Kamailio 加上的 key 與 flag（包括 `strict-source` 和 `port-latching`）以及 restore 帶的紀錄版本佔用。加入 `strict-source` 前上限是 717 bytes，加入 `port-latching` 前是 701 bytes。通話的第一個 2xx，若 offer 或 answer 連同 Call-ID 與兩個 tag 超過 684 bytes，會收到 500，因為 restore 會送出它們；若 answer、Call-ID、From tag 加上兩次 To tag 超過 688 bytes 也一樣，因為 answer 自己的請求就是這樣。媒體是一般的 RTP，所以 DTMF 按鍵和聲音一樣，沒有 [RFC 4733 第 6 節](https://www.rfc-editor.org/rfc/rfc4733#section-6) 要求的完整性保護。

開啟 chart 的 `kamailio.srtp` 後，Kamailio 也接受走 RTP/SAVP、沒有 DTLS fingerprint、SDES key 全是 AES_CM_128_HMAC_SHA1_80 且不帶 session parameter 的 offer，relay 會檢查每個 SRTP 封包的 authentication。它替每通電話（RTP/AVP 的也算）加上的 NG flag 會多佔 gate 1117 bytes 中的 48 bytes，所以 685、676、684、688 這四個上限分別變成 637、628、636、640。`kamailio.fork` 會從兩種 offer 的上限和 forked call 的 688 再各扣 63 bytes，`kamailio.rollback` 則從 re-INVITE 的 676 扣 5 bytes。

改開 `kamailio.dtls` 時，Kamailio 也接受 DTLS-SRTP 的 offer（[RFC 5763](https://www.rfc-editor.org/rfc/rfc5763)）：走 UDP/TLS/RTP/SAVP，只有一個 SHA-256 fingerprint 和一個 `a=setup`，沒有 SDES key。它的 2xx 也要符合同樣條件，setup 是 active 或 passive。relay 用自己的憑證在兩側各自終結 DTLS，拿每個 user agent 的憑證核對它的 fingerprint，也不向被叫提供 SDES key。上面的上限在這時各少 13 bytes。同時開啟 `kamailio.rollback` 沒有作用：re-INVITE 被拒後，Kamailio 一樣還原最後一組 offer 和 answer。開啟之前，每個 relay 都要先升級到 gate 會收 `SDES-off` 的版本：較舊的 gate 會拒絕所有通話，RTP/AVP 的也一樣。在實驗環境裡，M01 改走 DTLS-SRTP 的通話已通過，通話兩端都是 pjsua（[G4 基準紀錄](docs/baselines/g4.md)）。

gate 替 DTLS-SRTP 通話寫的 journal 紀錄和 RTP/AVP 通話一樣。把 offer 或 answer（建立通話時或 re-INVITE 的）、rollback 或 delete 送給 RTPengine 之前，它先寫一筆紀錄並 sync，內容是 request ID、Call-ID、tag、命令和 NG 請求的 SHA-256。RTPengine 的回覆另有一筆，帶同樣的 request ID、Call-ID 和 tag，加上回覆的 result，以及回覆去掉 cookie 後的 SHA-256。SDP 只透過這些雜湊進到 journal，所以從 journal 讀不出 fingerprint 或 `a=setup`。DTLS handshake 不經過 gate，所以 journal 也不會寫它有沒有成功。所有紀錄種類列在 [record.go](internal/journal/record.go)。

relay Pod 和 dra-voip-node 使用 `hostNetwork: true`。NetworkPolicy 對這種 Pod 有沒有作用，[要看叢集用的 network plugin](https://kubernetes.io/docs/concepts/services-networking/network-policies/#networkpolicy-and-hostnetwork-pods)，所以本專案不依賴它。

任何 Service 的 `externalIPs` 都不可以有區塊的位址，也不可以有 `kamailio.listen` 的位址。請啟用 API server 的 admission plugin [DenyServiceExternalIPs](https://kubernetes.io/docs/reference/access-authn-authz/admission-controllers/#denyserviceexternalips)，它預設是關閉的。它不會動現有 Service 的 `externalIPs`，所以啟用後要檢查一次這些 Service。load balancer 也不可以把這些位址分配給 Service；k3s 的 [ServiceLB](https://docs.k3s.io/networking/networking-services#service-load-balancer) 要停用，或讓它避開有區塊的節點和 Kamailio 的節點。然後確認沒有 Service 的 status 還留著這些位址。區塊或 Kamailio 要用新的位址前，這兩項檢查都要再做一次。

chart 假設叢集的 Pod Security 預設層級是 `baseline` 或更嚴格，設定在 API server 的 admission 設定裡，Helm chart 無法更改這個設定。`kube-system`、network plugin 的 namespace、release 的 namespace、Kamailio 的 namespace 和 relay namespace 要豁免或標成 `privileged`。其他元件可能也需要，例如 NVIDIA 的 GPU Operator；這些元件的 namespace 由叢集管理者逐一決定。kind 叢集的設定是 [hack/kind/pod-security.yaml](hack/kind/pod-security.yaml)。在 relay namespace 以外，新建的 host network Pod 若在 spec 裡讓任何一個 container 以使用者 10001（relay 的使用者）執行，chart 的 policy 會拒絕它。

有區塊的節點需要 nftables table `inet dravoip`，它計算送往每個區塊的封包數。kind 節點上由 [hack/kind/nft.sh](hack/kind/nft.sh) 建立，Helm chart 不會建立。這些計數器不丟棄封包。dra-voip-node 在這個 table 裡讀不到區塊的媒體計數器時，不會授予這個區塊；kubelet 會在 relay Pod 上以 `FailedPrepareDynamicResources` Event 回報錯誤。

`witness.source` 是 kamailio 時，第一個 relay 啟動之前，要在同一個 table 載入存取規則：只有 Kamailio 的位址可以送封包到 relay 的 gate，只有 relay 的使用者可以連到 RTPengine 的控制埠。chart 和 `nft.sh` 都不會載入這些規則，載入的方法見 [operations.md](docs/operations.md#the-access-rules-of-the-relays)。

節點、以 `hostNetwork` 執行的 workload 和叢集管理者都受信任。惡意租戶不在範圍內。[已知問題](docs/known-issues.md)列出第一版的限制，以及它們對管理者的影響。

各元件的 Prometheus metrics 預設關閉。[Metrics 文件](docs/metrics.md)說明如何開啟，並列出每個 metric 可用來判斷的告警或 rollback 訊號。

Helm chart 可以安裝在 Kubernetes 1.37 以上。在 1.37 上，`DRADeviceTaints` feature gate 必須維持開啟（預設就是開啟），因為不是空閒的區塊所帶的 taint 要靠它才會生效；1.38 起則固定開啟。CI 的 kind 測試在 Kubernetes v1.38.0 上執行，其中 [K02](docs/cases/g1.md#k02)、[K03](docs/cases/g1.md#k03) 和 G2 的 [path](docs/cases/g2.md#path) 也在 v1.37.0 上執行。admission 測試和實驗環境使用 v1.38.0。

叢集應執行 Kubernetes 1.37.4 以上。節點的 containerd 應為 2.3.9 或更新的 2.3 版，或 2.4.4 以上；runc 應為 1.5.4 或更新的 1.5 版，或 1.6.1 以上。這些版本修正的問題列在 [Kubernetes](https://github.com/kubernetes/kubernetes/blob/master/CHANGELOG/CHANGELOG-1.37.md)、[containerd](https://github.com/containerd/containerd/releases) 和 [runc](https://github.com/opencontainers/runc/releases) 的 release notes。實驗環境的 Kubernetes 節點由 [hack/lab/vm/install.sh](hack/lab/vm/install.sh) 安裝 containerd 2.3.9 和 runc 1.5.4，測試用的 kind 節點則是 kindest/base v20260820 帶的 containerd 2.3.4 和 runc 1.4.3。

## 規劃

第一個目標是單台伺服器的實驗環境：只用 IPv4，跑 Kamailio、RTPengine，以及會錄下對方聲音的 SIP user agent。媒體路徑最先完成，用固定端點，不經過 DRA，之後出問題時才有一條確定可用的路徑可以比對。接著完成的是 DRA 的部分，現在已在 main 上：dra-voip-node 發布區塊，每個 relay Pod 各有自己的 claim。[G1 基準紀錄](docs/baselines/g1.md)列出 13 項 G1 驗收案例的通過結果。下一步讓通話經過 DRA 分配的 relay，同一階段也處理 relay 的排空。再下一階段處理故障，例如通話進行中的 driver 重啟。第一版不會嘗試在 relay Pod 被強制終止時保住進行中的通話。

## 執行展示

`make demo` 會執行 [hack/demo/demo.sh](hack/demo/demo.sh)，每次執行在 `_output/demo/` 底下開一個新的目錄。除了 kind v0.33.0、kubectl 和 jq，它還需要下面媒體測試需要的一切。展示會自己建置用到的 image，只有 Kamailio 和 PostgreSQL 的除外：開始前先 pull chart 的 [values.yaml](deployments/helm/dra-voip/values.yaml) 固定的這兩個 image，否則展示會停下來，印出該執行的 `podman pull` 指令。它會下載 Helm，以及建置 Kubernetes v1.38.0 kind 節點 image 所需的檔案，所以第一次執行需要網路。DRA VoIP 各程式的 image 是從 HEAD 建置，work tree 有未提交的變更時，展示不會開始。

展示會在 podman 上建立 kind 叢集 `dravoip-g1-demo`，兩個 worker 各有一個區塊，再安裝 chart，由 chart 在 control plane 節點上執行 Kamailio、它的 PostgreSQL 和 Kamailio executor。接著以 `Relay` 物件要三個 relay，由 voip-controller 建立它們的 Pod。relay-1 就緒並成為 Kamailio 的候選之後，一個 SIP user agent 經過 Kamailio 打給另一個，通話 20 秒，這時只有 relay-1 一個 relay。之後 relay-2 拿到另一個區塊，relay-3 因為沒有空出來的區塊而停在 Pending。展示用 `RelayDrain` 物件排空 relay-1，voip-controller 刪除它的 Pod，relay-3 就在 relay-1 用過的區塊上執行。最後展示檢查兩邊都聽到對方、媒體走的是 relay-1 的區塊、這個區塊是排空而不是隔離，把結果寫進執行目錄的 `verdict.txt`。每個步驟都記在同一個目錄的 `steps.txt`，`summary/summary.txt` 說明 `summary/` 裡大部分檔案的內容。

結束時，就算中途失敗，展示也會刪除叢集，連同它的本機 registry 和 podman 網路。設定 `DEMO_KEEP=1` 就會保留：用 `kubectl --kubeconfig RUN_DIR/cluster/kubeconfig` 查看叢集，要刪除時執行 `hack/kind/cluster.sh delete dravoip-g1-demo RUN_DIR/cluster`。執行目錄和展示建置的 image 都會留著。

`make demo-handover` 會執行 [hack/demo/handover.sh](hack/demo/handover.sh)，用和展示相同的方式建立叢集 `dravoip-g1-handover`，但叢集裡沒有 Kamailio，媒體測試的通話由 g0run 撥打。`voip-ns1` 的 relay-a 拿到第一個 worker 的區塊，`voip-ns2` 的 relay-b 只能在那個 worker 上執行，所以停在 Pending 等這個區塊。在經過 relay-a 的通話中，腳本會刪除那個 worker 上的 dra-voip-node Pod；通話的雙向媒體必須不中斷，relay-a 的 epoch、行程和 gate socket 也必須不變。接著刪除 relay-a，relay-b 拿到區塊後，第二通電話經過 relay-b。執行目錄裡的 `timeline.tsv` 列出每個步驟的時間和讀取的時鐘。nightly-kind.yml 每晚會執行這支腳本。

`make demo-sharedip` 會執行 [hack/demo/sharedip.sh](hack/demo/sharedip.sh)，用和 `make demo-handover` 相同的方式建立叢集 `dravoip-g1-sharedip`，每個 worker 各有兩個區塊。`voip-ns1` 的 relay-a 和 `voip-ns2` 的 relay-b 只能在第一個 worker 上執行，DRA 從那個 worker 的區塊中各分一個給它們，所以兩個 relay 都在那個 worker 唯一的 IPv4 位址上監聽。接著兩通電話同時進行，各經過一個 relay。每一端都必須聽到對方，也不能錄到另一通電話的任何一個測試音。在 worker 裡的封包擷取不能有任何一通電話的封包出現在另一個 relay 的埠上，每個 relay 也只能在自己區塊的埠上持有 socket。封包擷取經由 `podman unshare` 執行，所以腳本需要 podman。nightly-kind.yml 每晚也會執行這支腳本。

voip-relay 有兩種方式啟動 RTPengine。用 `--demo-media` 時（只有 `make demo-handover`、`make demo-sharedip` 和測試用的叢集這樣用），它不送 ConfirmStart 就啟動 RTPengine。用 `--protocol=2` 時（chart 值 `relay.protocol=2` 會設定它），它先送出 ConfirmStart，等 dra-voip-node 回覆 OK 才啟動 RTPengine；這需要 witness 來源 `kamailio`。這個來源是 chart 的預設值，用這個來源時，chart 會在一個 control plane 節點上用同一個 Pod 執行 Kamailio、它的 PostgreSQL 和寫入 witness 的 Kamailio executor，並給 voip-controller `--control-term`；這需要設定 `kamailio.listen` 和 `kamailio.uaList`。用 `--demo-media` 的那兩個展示安裝 chart 時設定 `witness.source=none`，這種 witness 不涵蓋任何 Kamailio dialog。chart 的 RBAC 規則讓 dra-voip-node 可以寫入任何節點的 ResourceSlice；它的 admission policy 只讓它寫自己節點的 `dra.voip` slice。`dra.voip` 以外的每個 DeviceClass 都要有一個 selector，以 `device.driver ==` 和另一個 driver 的名稱（加引號）開頭，後面只接 `&&` 的條件。這個 selector 不能有 `//`、反斜線或三重引號，在字串裡也不行；括號外不能有 `?`，括號最多四層。policy 和它的 binding 都在的時候，class 一寫入就會檢查。`helm upgrade` 會在更動任何東西之前檢查已經存在的 class，`helm install` 則是在裝好 chart 的 CRD 之後、建立其他物件之前檢查；用戶端的 dry run（`helm template` 預設就是這樣）不會檢查任何 class。列在 chart 值 `uncheckedDeviceClasses` 裡的 class 不受檢查，所以只列不會選到 `dra.voip` 裝置的 class。

## 執行媒體測試

先用 `hack/build-images.sh pjsua rtpengine nft-helper` 建置 pjsua、RTPengine 和 nft-helper 的 image，再執行 `make smoke-g0a`。它會先執行 `g0run m01`：打一通電話，打完檢查封包擷取檔，並確認兩邊都錄到對方的測試音。接著執行 `g0run portblock`，打同樣的電話，在通話接通 8 秒後丟棄其中一邊送往 relay 的媒體。兩次執行有任何一次失敗，這個 target 就失敗。主機上要有 rootless podman 和 tcpdump。可用記憶體要超過 4 GiB，否則不會開始。測試本身不建置也不下載 image；缺少 pjsua、RTPengine 或 Kamailio 的 image 時，會印出該執行的指令。

測試會把每次執行的檔案留在 `_output/g0a/` 底下的一個目錄。要列出某次執行裡 Kamailio 送給 relay 的每則 NG 請求和它的位元組數，對那個目錄執行 `go run ./test/media/cmd/g0run ng-sizes -dir DIR`。它只讀該次執行的 `capture` 目錄，輸出 JSON。tcpdump 回報掉了封包，或擷取檔不完整時，它會印出錯誤，不輸出結果。libpcap 1.11.1 起，tcpdump 回報的介面丟棄數也包含其他原因的丟棄，所以完整的擷取也可能被拒絕。

## 相關專案

這份設計參考了 [gke-labs/dravip](https://github.com/gke-labs/dravip)，一個為 Pod 線上遷移管理浮動 IP 位址的 DRA driver。[KubeVoIP](https://github.com/kubevoip/kubevoip) 是給 SIP 平台用的 Kubernetes operator，會執行 Kamailio gateway 和 RTPengine media relay。

## 授權

DRA VoIP 以 [Apache License 2.0](LICENSE) 授權。
