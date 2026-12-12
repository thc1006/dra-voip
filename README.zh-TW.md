# DRA VoIP

[English](README.md)

DRA VoIP 是給 VoIP 用的 Kubernetes [Dynamic Resource Allocation](https://kubernetes.io/docs/concepts/resource-management/dynamic-resource-allocation/)（DRA）driver。每個 [RTPengine](https://github.com/sipwise/rtpengine) relay Pod 各申請一組固定的 IP 位址與 UDP 埠區塊，SIP proxy [Kamailio](https://github.com/kamailio/kamailio) 讓每通電話留在它的 relay 上。電信領域常用 DRA 指 Diameter Routing Agent，這裡指的是 Kubernetes 的功能。

DRA driver 是 [dra-voip-node](cmd/dra-voip-node)，它發布節點上的區塊，並替 relay Pod 準備好區塊。[voip-controller](cmd/voip-controller) 回應各節點的 witness 請求。[voip-relay](cmd/voip-relay) 在每個 relay Pod 裡執行，向 dra-voip-node 申請啟動 relay 的授權。[Helm chart](deployments/helm/dra-voip) 會安裝 dra-voip-node 和 voip-controller。`make demo` 會在 kind 叢集上跑起這些元件，並讓一通電話經過一個由 DRA 分配區塊的 relay。

這個 repo 另外有一個不經過 DRA 的[媒體測試](test/media)：在 rootless podman 容器裡，讓兩個 SIP user agent（pjsua）透過 Kamailio 和 RTPengine 打一通電話。[驗收表](docs/acceptance.md)記錄每個驗收案例的判定結果。

## 設計

Media relay 會把自己的 IP 位址和埠寫進通話的 SDP，通話兩端再把 RTP 送到那裡。所以進行中的通話，要靠這組位址和埠一直不變。Kamailio 也必須把同一通電話的每個控制命令，送到負責這通電話的 relay。

一個端點區塊包含 RTPengine 在某個節點上綁定的 IP 位址、寫進 SDP 的 IP 位址、一段媒體用的 UDP 埠範圍，以及一個接收 Kamailio 控制命令的 UDP 埠。這些區塊在 ResourceSlice 裡發布成 device，每個 relay Pod 各申請一個。Kubernetes 會挑一個空閒區塊，把 Pod 排到該區塊所在的節點。沒有空閒區塊時，Pod 就停在 Pending。節點上的 DRA driver 把區塊當成設定交給 RTPengine。運作中的 relay 會一直保有自己的區塊，所以新增 relay 時，正在處理通話的 relay 位址和埠都不會變。

要排空某個 relay 時，Kamailio 先停止把新通話送給它。最後一通電話結束後才刪除 Pod，確認清理完成後，區塊才能再分配。

## 規劃

第一個目標是單台伺服器的實驗環境：只用 IPv4，跑 Kamailio、RTPengine，以及會錄下對方聲音的 SIP user agent。媒體路徑最先完成，用固定端點，不經過 DRA，之後出問題時才有一條確定可用的路徑可以比對。接著完成的是 DRA 的部分，現在已在 main 上：dra-voip-node 發布區塊，每個 relay Pod 各有自己的 claim。[G1 基準紀錄](docs/baselines/g1.md)列出 13 項 G1 驗收案例的通過結果。下一步讓通話經過 DRA 分配的 relay，同一階段也處理 relay 的排空。再下一階段處理故障，例如通話進行中的 driver 重啟。第一版不會嘗試在 relay Pod 被強制終止時保住進行中的通話。

## 執行展示

`make demo` 會執行 [hack/demo/demo.sh](hack/demo/demo.sh)，每次執行在 `_output/demo/` 底下開一個新的目錄。除了 kind v0.33.0、kubectl 和 jq，它還需要下面媒體測試需要的一切。展示會自己建置用到的 image，只有 Kamailio 的除外：開始前先 pull 固定版本的 Kamailio image，否則展示會停下來，印出該執行的 `podman pull` 指令。它會下載 Helm，以及建置 Kubernetes v1.37.4 kind 節點 image 所需的檔案，所以第一次執行需要網路。DRA VoIP 各程式的 image 是從 HEAD 建置，work tree 有未提交的變更時，展示不會開始。

展示會在 podman 上建立 kind 叢集 `dravoip-g1-demo`，兩個 worker 各有一個區塊，再安裝 chart。接著在 `voip-relays` ConfigMap 裡列出三個 relay，由 voip-controller 建立它們的 Pod：relay-1 和 relay-2 各拿到一個區塊，relay-3 因為沒有空出來的區塊而停在 Pending。展示用 g0run 讓媒體測試的那通電話經過 relay-1，然後刪除 relay-1，等到 relay-3 在 relay-1 用過的區塊上執行。每個步驟都記在執行目錄的 `steps.txt`，`summary/summary.txt` 說明 `summary/` 裡其他檔案的內容。

結束時，就算中途失敗，展示也會刪除叢集，連同它的本機 registry 和 podman 網路。設定 `DEMO_KEEP=1` 就會保留：用 `kubectl --kubeconfig RUN_DIR/cluster/kubeconfig` 查看叢集，要刪除時執行 `hack/kind/cluster.sh delete dravoip-g1-demo RUN_DIR/cluster`。執行目錄和展示建置的 image 都會留著。

只有展示會讓 voip-relay 啟動 RTPengine，用的是 `--demo-media` 旗標。展示以外，voip-relay 目前不會啟動 RTPengine。chart 預設的 witness 來源 `kamailio` 還沒有實作，用這個值時 voip-controller 一啟動就會結束。展示安裝 chart 時設定 `witness.source=none`，這種 witness 不涵蓋任何 Kamailio dialog。chart 目前只安裝了一部分的 admission policy。它的 RBAC 規則讓 dra-voip-node 可以寫入任何節點的 ResourceSlice；policy 把它的 `dra.voip` slice 限制在自己節點的，但不管其他 driver 的 slice。

## 執行媒體測試

先用 `hack/build-images.sh pjsua rtpengine nft-helper` 建置 pjsua、RTPengine 和 nft-helper 的 image，再執行 `make smoke-g0a`。它會先執行 `g0run m01`：打一通電話，打完檢查封包擷取檔，並確認兩邊都錄到對方的測試音。接著執行 `g0run portblock`，打同樣的電話，在通話接通 8 秒後丟棄其中一邊送往 relay 的媒體。兩次執行有任何一次失敗，這個 target 就失敗。主機上要有 rootless podman 和 tcpdump。可用記憶體要超過 4 GiB，否則不會開始。測試本身不建置也不下載 image；缺少 pjsua、RTPengine 或 Kamailio 的 image 時，會印出該執行的指令。

測試會把每次執行的檔案留在 `_output/g0a/` 底下的一個目錄。要列出某次執行裡 Kamailio 送給 relay 的每則 NG 請求和它的位元組數，對那個目錄執行 `go run ./test/media/cmd/g0run ng-sizes -dir DIR`。它只讀該次執行的 `capture` 目錄，輸出 JSON。tcpdump 回報掉了封包，或擷取檔不完整時，它會印出錯誤，不輸出結果。libpcap 1.11.1 起，tcpdump 回報的介面丟棄數也包含其他原因的丟棄，所以完整的擷取也可能被拒絕。

## 相關專案

這份設計參考了 [gke-labs/dravip](https://github.com/gke-labs/dravip)，一個為 Pod 線上遷移管理浮動 IP 位址的 DRA driver。[KubeVoIP](https://github.com/kubevoip/kubevoip) 是給 SIP 平台用的 Kubernetes operator，會執行 Kamailio gateway 和 RTPengine media relay。

## 授權

DRA VoIP 以 [Apache License 2.0](LICENSE) 授權。
