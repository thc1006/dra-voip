# DRA VoIP

以 Kubernetes Dynamic Resource Allocation 分配 VoIP RTP 端點。

[English](README.md)

DRA VoIP 是一份設計：讓 Kubernetes 叢集裡的每個 RTP relay，都透過 [Dynamic Resource Allocation](https://kubernetes.io/docs/concepts/resource-management/dynamic-resource-allocation/)（DRA）取得一組固定的 IP 位址與 UDP 埠區塊。Relay 使用 [RTPengine](https://github.com/sipwise/rtpengine)，由 SIP proxy [Kamailio](https://github.com/kamailio/kamailio) 控制。電信領域常用 DRA 指 Diameter Routing Agent，這裡指的是 Kubernetes 的功能。

目前還沒有 DRA 的程式碼。這個 repo 裡有一個不經過 DRA 的[媒體測試](test/media)：在 rootless podman 容器裡，讓兩個 SIP user agent（pjsua）透過 Kamailio 和 RTPengine 打一通電話。執行 `make smoke-g0a` 會打這通電話，打完檢查封包擷取檔，並確認兩邊都錄到對方的測試音。[驗收表](docs/acceptance.md)裡的案例目前都是 PENDING，媒體基線的進度記在 [#36](https://github.com/thc1006/dra-voip/issues/36)。

## 設計

Media relay 會把自己的 IP 位址和埠寫進通話的 SDP，通話兩端再把 RTP 送到那裡。所以進行中的通話，要靠這組位址和埠一直不變。Kamailio 也必須把同一通電話的每個控制命令，送到負責這通電話的 relay。

一個端點區塊包含 RTPengine 在某個節點上綁定的 IP 位址、寫進 SDP 的 IP 位址、一段媒體用的 UDP 埠範圍，以及一個接收 Kamailio 控制命令的 UDP 埠。這些區塊在 ResourceSlice 裡發布成 device，每個 relay Pod 各申請一個。Kubernetes 會挑一個空閒區塊，把 Pod 排到該區塊所在的節點。沒有空閒區塊時，Pod 就停在 Pending。節點上的 DRA driver 把區塊當成設定交給 RTPengine。運作中的 relay 會一直保有自己的區塊，所以新增 relay 時，正在處理通話的 relay 位址和埠都不會變。

要排空某個 relay 時，Kamailio 先停止把新通話送給它。最後一通電話結束後才刪除 Pod，確認清理完成後，區塊才能再分配。

## 規劃

第一個目標是單台伺服器的實驗環境：只用 IPv4，跑 Kamailio、RTPengine，以及會錄下對方聲音的 SIP user agent。第一步在固定端點上打通媒體路徑，不經過 DRA，之後出問題時才有一條確定可用的路徑可以比對。接著做 DRA 的部分：DRA driver 發布區塊，每個 relay Pod 各有自己的 claim。兩個區塊配三個 relay 時，應該有兩個執行、一個停在 Pending。接下來讓通話經過 DRA 分配的 relay，同一階段也處理 relay 的排空。再下一階段處理故障，例如通話進行中的 driver 重啟。第一版不會嘗試在 relay Pod 被強制終止時保住進行中的通話。

## 執行媒體測試

先用 `hack/build-images.sh pjsua rtpengine` 建置 pjsua 和 RTPengine 的 image，再執行 `make smoke-g0a`，它會建置並執行 `g0run m01`。主機上要有 rootless podman 和 tcpdump。可用記憶體要超過 4 GiB，否則不會開始。測試本身不建置也不下載 image；缺哪一個，包括固定版本的 Kamailio image，都會印出該執行的指令。

測試會把每次執行的檔案留在 `_output/g0a/` 底下的一個目錄。要列出某次執行裡 Kamailio 送給 relay 的每則 NG 請求和它的位元組數，對那個目錄執行 `go run ./test/media/cmd/g0run ng-sizes -dir DIR`。它只讀該次執行的 `capture` 目錄，輸出 JSON。tcpdump 回報掉了封包，或擷取檔不完整時，它會印出錯誤，不輸出結果。libpcap 1.11.1 起，tcpdump 回報的介面丟棄數也包含其他原因的丟棄，所以完整的擷取也可能被拒絕。

## 相關專案

這份設計參考了 [gke-labs/dravip](https://github.com/gke-labs/dravip)，一個為 Pod 線上遷移管理浮動 IP 位址的 DRA driver。[KubeVoIP](https://github.com/kubevoip/kubevoip) 是給 SIP 平台用的 Kubernetes operator，會執行 Kamailio gateway 和 RTPengine media relay。

## 授權

DRA VoIP 以 [Apache License 2.0](LICENSE) 授權。
