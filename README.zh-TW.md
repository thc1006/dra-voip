# DRA VoIP

以 Kubernetes Dynamic Resource Allocation 分配 VoIP RTP 端點。

[English](README.md)

DRA VoIP 是一份設計：讓 Kubernetes 叢集裡的每個 RTP relay，都透過 [Dynamic Resource Allocation](https://kubernetes.io/docs/concepts/resource-management/dynamic-resource-allocation/)（DRA）取得一組固定的 IP 位址與 UDP 埠區塊。Relay 使用 [RTPengine](https://github.com/sipwise/rtpengine)，由 SIP proxy [Kamailio](https://github.com/kamailio/kamailio) 控制。電信領域常用 DRA 指 Diameter Routing Agent，這裡指的是 Kubernetes 的功能。

目前還沒有 DRA 的程式碼。這個 repository 包括 CI 設定，以及 [`docs/acceptance.md`](docs/acceptance.md) 裡的驗收案例狀態表。[`test/media`](test/media) 放的是第一個媒體測試的程式。這個測試在 rootless podman 容器裡，讓兩個 pjsua user agent 透過 Kamailio 和 RTPengine 打一通電話。執行 `make smoke-g0a` 會打這通電話，打完再檢查封包擷取檔和錄下的聲音。另外還有 pjsua、SIPp、RTPengine 和 nftables 輔助工具 image 的 Containerfile。

這個測試需要主機上有 rootless podman 和 tcpdump，而且可用記憶體要超過 4 GiB，否則不會開始。這個門檻可以用 `SMOKE_MIN_AVAILABLE_GIB` 或 `DRAVOIP_MIN_AVAILABLE_GIB` 改成別的 GiB 數。它不會自己建置或下載 image。pjsua 和 RTPengine 的 image 由 `hack/build-images.sh pjsua rtpengine` 建置，Kamailio 用的是固定版本的 image。缺少哪一個，測試會印出該執行的指令。

## 設計

Media relay 會把自己的 IP 位址和埠寫進通話的 SDP，通話兩端再把 RTP 送到那裡。所以進行中的通話，要靠這組位址和埠一直不變。Kamailio 也必須把同一通電話的每個控制命令，送到負責這通電話的 relay。

在這份設計裡，一個端點區塊包含 RTPengine 在某個節點上綁定的 IP 位址、寫進 SDP 的 IP 位址、一段媒體用的 UDP 埠範圍，以及一個給 RTPengine NG 控制協定用的 UDP 埠。這些區塊在 ResourceSlice 裡發布成 device，每個 relay Pod 各申請一個。Kubernetes 會挑一個空閒區塊，把 Pod 排到該區塊所在的節點。沒有空閒區塊時，Pod 就停在 Pending。節點上的 DRA driver 把區塊當成設定交給 RTPengine。運作中的 relay 會一直保有自己的區塊，所以新增 relay 不會動到既有的區塊。

要讓某個 relay 退出服務時，Kamailio 先停止把新通話送給它。最後一通電話結束後才刪除 Pod，確認清理完成後，區塊才能再分配。

## 規劃

第一個目標是單台伺服器的實驗環境：只用 IPv4，跑 Kamailio、RTPengine，以及兩個會錄下對方聲音的 SIP user agent。第一步在固定端點上打通媒體路徑，不經過 DRA，之後出問題時才有一條確定可用的路徑可以比對。接著做 DRA 的部分：發布區塊、node driver，以及每個 relay 各一個 claim。兩個區塊配三個 relay 時，應該有兩個執行、一個停在 Pending。接下來讓通話經過 DRA 分配的 relay，下一階段再處理通話進行中的 driver 重啟與計畫性排空。第一版不會嘗試在 relay Pod 被強制終止時保住進行中的通話。

## 相關專案

這份設計參考了 [gke-labs/dravip](https://github.com/gke-labs/dravip)，這是一個管理浮動 IP 位址、用於 Pod 線上遷移的 DRA driver。[KubeVoIP](https://github.com/kubevoip/kubevoip) 是 SIP 平台的 Kubernetes operator，可以執行 Kamailio gateway 和 RTPengine media relay。

## 授權

DRA VoIP 以 [Apache License 2.0](LICENSE) 授權。
