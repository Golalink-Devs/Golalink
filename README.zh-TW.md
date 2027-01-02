# Golalink

[![ci](https://github.com/Golalink-Devs/Golalink/actions/workflows/ci.yml/badge.svg)](https://github.com/Golalink-Devs/Golalink/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/Golalink-Devs/Golalink?include_prereleases)](https://github.com/Golalink-Devs/Golalink/releases)
[![nightly](https://github.com/Golalink-Devs/Golalink/actions/workflows/nightly.yml/badge.svg)](https://github.com/Golalink-Devs/Golalink/actions/workflows/nightly.yml)
[![container](https://img.shields.io/badge/ghcr.io-golalink-2496ED?logo=docker&logoColor=white)](https://github.com/Golalink-Devs/Golalink/pkgs/container/golalink)
[![licence](https://img.shields.io/github/license/Golalink-Devs/Golalink)](LICENSE)
[![go](https://img.shields.io/github/go-mod/go-version/Golalink-Devs/Golalink)](go.mod)

[English](README.md) · **繁體中文**

用 Go 寫的獨立 Discord 音訊節點，實作 Lavalink v4 的 REST 與 WebSocket 協定。

Golalink 自己跟 Discord 的語音閘道溝通。你的機器人留在主閘道上，把
`VOICE_STATE_UPDATE` 和 `VOICE_SERVER_UPDATE` 轉過來，再用 Lavalink API 控制播放。
不需要 Java、不需要 CGO、不需要 Discord 機器人權杖。FFmpeg 和 yt-dlp 都是選配。

## 功能

- Lavalink v4 的曲目載入、播放器與 session 管理、`info` 與 `stats`。
- 原生支援 YouTube、SoundCloud 與 Bilibili。Bilibili 直接播放 DASH 音軌。
- 從 Spotify、Deezer 和 [Apple Music](docs/sources.md#apple-music) 讀取曲目資料，再從 YouTube 播放比對到的歌曲。
- WebSocket 事件：`ready`、`stats`、`playerUpdate`、曲目開始／結束／例外／卡住、語音連線關閉。
- Session 續用，客戶端重連期間事件會先緩衝。
- 48 kHz 立體聲 Opus、每包 20 ms：音量、暫停、seek、停止、`endTime`、`noReplace`、`userData`。
- 透過 DisGo 接上 Discord 語音閘道、UDP 傳輸與 DAVE。
- MP3、WAV、任意位元深度的 FLAC、Ogg Vorbis、Ogg Opus、Ogg FLAC、ADTS 或 MP4 裡的 AAC、
  WebM 裡的 Opus，全部在行程內解碼、重採樣並編成 Opus。
- 最多八聲道的環繞曲目，用跟 FFmpeg 相同的混音折成兩聲道。
- 十個標準濾鏡全部在行程內執行，包含 `timescale`。
- 走 LavaLyrics 路由的逐行歌詞，來源是 LRCLIB，LRCLIB 沒有的曲目再向 YouTube Music 自己的目錄要。
- [推薦曲目](docs/recommendations.md)，可用於自動播放，來源包括 Spotify、YouTube Music、YouTube、SoundCloud、Deezer 與 Apple Music，並可互相備援。播放佇列仍由機器人管理。
- Prometheus 指標、結構化主控台與檔案日誌、正常關閉。

## 安裝

### 現成執行檔

在 [GitHub Releases](https://github.com/Golalink-Devs/Golalink/releases) 下載對應平台的壓縮檔與 `checksums.txt`。
以下以 Linux x86-64 為例，請把 `VERSION` 換成檔名中的版本。

```sh
tar -xzf golalink_VERSION_linux_amd64.tar.gz
export GOLALINK_PASSWORD='a-long-random-password'
./golalink_VERSION_linux_amd64/golalink
```

| 平台 | 架構 |
|---|---|
| Windows | x86-64 |
| Linux | x86-64、ARM64 |
| macOS | x86-64、Apple silicon |
| 容器 | `linux/amd64`、`linux/arm64`、`linux/arm/v7`、`linux/ppc64le` |

手動執行 nightly 工作流程時，會更新 [nightly 預先發行版](https://github.com/Golalink-Devs/Golalink/releases/tag/nightly)。

### 容器

```sh
docker build -t golalink .
docker run -d --name golalink \
  -p 127.0.0.1:2333:2333 \
  -e GOLALINK_PASSWORD=a-long-random-password \
  -v golalink-tools:/app/.tools \
  golalink
```

工作流程會將映像發布到 `ghcr.io/golalink-devs/golalink`，正式發行使用 `latest`，
手動執行 nightly 則使用 `nightly`。映像裡已經有 FFmpeg。yt-dlp 會在第一次啟動時
下載到 volume 裡，之後重複使用。
容器以非 root 使用者執行。下方的 Docker Compose 範例使用唯讀檔案系統。

### 從原始碼建置

```sh
go build -trimpath -o bin/golalink ./cmd/golalink
```

需要 Go 1.27 或更新。執行時需要什麼見[執行需求](#執行需求)。

## 執行需求

Golalink 在行程內解碼、套濾鏡並編成 Opus，所以它支援的格式不需要任何外部程式。
FFmpeg（需含 libopus）是它不支援的那少數格式的備援，而且只從 `.tools` 讀取、
不查 `PATH`，這樣不管機器上裝了什麼，每個節點跑的都是一樣的建置。容器中介資料
也是在行程內解析的，所以不需要安裝任何探測用的執行檔。

兩個 helper 都是選配：

- 沒有 FFmpeg，節點照樣啟動，行程內管線涵蓋的格式全部能播。只有 HE-AAC、多聲道
  AAC、以及 WebM 裡的 Vorbis 或 AAC 會載入失敗。把值寫成 `none` 就是明確關掉，
  也不會去下載。
- YouTube、SoundCloud 和 Bilibili 都有原生支援，yt-dlp 可選用。`autoDownload` 開著時
  會在第一次啟動下載。

見[設定](docs/configuration.md#media-tools)。

## 啟動

每個平台都是同樣三步：建置或解壓、設密碼、啟動。

### Windows

```powershell
go build -trimpath -o bin\golalink.exe .\cmd\golalink
$env:GOLALINK_PASSWORD = 'a-long-random-password'
.\bin\golalink.exe
```

### Linux 與 macOS

```sh
go build -trimpath -o bin/golalink ./cmd/golalink
export GOLALINK_PASSWORD='a-long-random-password'
./bin/golalink
```

macOS 上抓下來的 FFmpeg 沒有簽章，Gatekeeper 可能會擋。遇到就用 Homebrew 裝一份，
再把設定指過去 —— `ffmpeg: /opt/homebrew/bin/ffmpeg` —— 因為單純的名字只代表
「`.tools` 裡的檔案」。不需要那些格式的話，寫 `none` 也可以。

### Docker

```sh
export GOLALINK_PASSWORD='a-long-random-password'
docker compose up -d
docker compose logs -f
```

Golalink 預設聽 `127.0.0.1:2333`。要接受遠端客戶端就設
`GOLALINK_ADDRESS=0.0.0.0:2333`，但對外開放前請先加上 TLS 或來源限制。

## 設定

`config.example.yaml` 列出每個選項，各有一行註解。複製一份再改你要的：

```sh
cp config.example.yaml config.yaml
```

```powershell
Copy-Item config.example.yaml config.yaml
```

沒給 `-config` 時，Golalink 會在工作目錄找 `config.yaml`、`config.yml` 或
`config.json`，所以解壓後的 release 直接跑就行。環境變數一律覆蓋檔案。欄位名稱
是嚴格比對的：打錯字會讓啟動失敗，不會被默默忽略。

`golalink -check` 會驗證設定與 media helper 後直接結束，不會開始監聽。

[設定](docs/configuration.md)文件記載了每個選項與環境變數。

要播放需要登入的 Bilibili 影片，可將帳號的 `SESSDATA` Cookie 值填入 `bilibiliSessdata`，
或透過 `GOLALINK_BILIBILI_SESSDATA` 環境變數傳入。

Apple Music 的歌曲、專輯、藝人連結和 `amsearch:` 搜尋預設透過 iTunes 查詢，不需憑證。
載入 Apple Music 目錄中的播放清單則需要自行提供 Apple Music API 開發者權杖
（`appleMusicDeveloperToken` 或 `GOLALINK_APPLE_MUSIC_DEVELOPER_TOKEN`）。
設定權杖後，所有 Apple Music 查詢都會改用目錄 API。連結採用網址中的國家或地區代碼，
搜尋則使用 `appleMusicStorefront`（預設 `US`）。Golalink 只讀取曲目資料，不會從 Apple 取得音訊。

## 連接機器人

用支援 v4.2 `channelId` 的客戶端，指向 Golalink：

```http
Authorization: your-node-password
User-Id: your-discord-bot-user-id
Client-Name: your-client/1.0.0
```

連上 `/v4/websocket`，讀出 `ready.sessionId`，然後載入曲目：

```http
GET /v4/loadtracks?identifier=ytsearch%3Anever%20gonna%20give%20you%20up
Authorization: your-node-password
```

從結果裡挑一筆，把它的 `encoded` 當成 `track.encoded`，連同由機器人語音狀態與
語音伺服器事件組出來的 `voice` 物件，送進
`PATCH /v4/sessions/{sessionId}/players/{guildId}`。

載入 Bilibili 時，將 `https://www.bilibili.com/video/BV1GJ411x7h7/` 這類網址傳給
`identifier`。分 P 影片可在網址加上 `?p=2` 選播第二段。

有兩個地方常讓人卡住。搜尋結果不能當成單一曲目的 `identifier`，要傳 `encoded`。
還有播放開始的時機是收到 `TrackStartEvent`，不是 REST 呼叫回傳的時候。

## 推薦曲目與自動播放

播放佇列清空時，可以詢問接下來適合播什麼：

```http
POST /v4/recommendations
Authorization: your-node-password
Content-Type: application/json

{"seedTracks": ["<encoded>"], "excludeTracks": ["<encoded>"], "limit": 5}
```

回應中是帶有 `encoded` 的一般曲目，並會說明由哪個來源提供、其他來源為何被略過。
Golalink 不會自行把曲目加入佇列或開始播放。請把最近播過的曲目放進
`excludeTracks`，避免重複推薦。

YouTube Music、YouTube、Deezer 與 SoundCloud 不需憑證即可使用。Spotify 只開放
給獲准的應用程式，Apple Music 則需要開發者權杖。使用 LavaSrc 的 `sprec:`
識別碼時，若 Spotify 沒有結果，也會改由這些來源提供。詳見
[推薦曲目](docs/recommendations.md)與[自動播放範例](examples/autoplay/README.md)。

## 端點

| 端點 | 用途 |
|---|---|
| `GET /version` | 協定版本 |
| `GET /healthz` | 存活檢查，不需驗證 |
| `GET /v4/info` | 已啟用的來源、版本、濾鏡 |
| `GET /v4/stats` | Lavalink 形狀的統計 |
| `POST /v4/recommendations` | 依指定曲目推薦後續曲目 |
| `GET /v4/recommendations/providers` | 推薦來源與其健康狀態 |
| `GET /v4/lyrics` | 指定 encoded 曲目的歌詞 |
| `GET /v4/sessions/{sessionId}/players/{guildId}/track/lyrics` | 播放器目前這首的歌詞 |
| `GET /metrics` | Prometheus 指標，需要節點密碼 |

`/v4/metrics` 跟 `/metrics` 提供同樣的指標。

`/healthz` 和 `/version` 刻意不驗證，讓容器編排系統能探測行程。其餘一律需要節點密碼 `/v4/info` 和 `/v4/stats` 也接受管理金鑰。

## 管理 API

設定 `adminKey`（或 `GOLALINK_ADMIN_KEY`）即可啟用 `/v4/admin` 路由。這些路由在
`Authorization` 帶的是管理金鑰，不是節點密碼；未設定金鑰時一律回 404。管理金鑰不可與密碼相同。

| 端點 | 用途 |
|---|---|
| `GET /v4/admin/bots` | 目前有連線的機器人（Discord 使用者 ID） |
| `POST /v4/admin/bots/{userId}/disconnect` | 中斷該機器人所有連線並銷毀其播放器；之後仍可重連 |
| `GET /v4/admin/suspensions` | 停權中的機器人 |
| `PUT /v4/admin/suspensions/{userId}` | 停權並中斷該機器人；可選 body：`{"durationSeconds": 3600, "reason": "..."}` |
| `DELETE /v4/admin/suspensions/{userId}` | 解除停權 |

停權中的機器人連 WebSocket 會收到 403。未給 `durationSeconds` 的停權會持續到被解除；
停權只存在記憶體中，重啟節點即清除。被中斷的連線以關閉碼 4000 關閉，被停權的則為 4003。

## 專案結構

```text
cmd/golalink/       進入點
internal/config/    設定載入與驗證
internal/logging/   主控台與檔案日誌、啟動字樣
internal/tools/     media helper 的尋找與下載
internal/server/    HTTP、WebSocket、session、指標、歌詞路由
internal/player/    播放狀態、事件與取消
internal/source/    YouTube、SoundCloud、Bilibili、Spotify、Deezer、Apple Music、HTTP、yt-dlp
internal/audio/     FFmpeg 管線、濾鏡、Ogg 與 Opus 封裝
internal/audio/pure/        行程內解碼器、重採樣器與 Opus 編碼器
internal/audio/dispatch/    在兩個音訊引擎之間選擇
internal/lyrics/    歌詞來源與 LRC 解析
internal/recommend/ 推薦引擎：備援、過濾、快取、斷路器
internal/voice/     DisGo 與 DAVE 傳輸
internal/protocol/  Lavalink JSON 型別與曲目編解碼
internal/netguard/  對外 URL、DNS 與 IP 限制
internal/system/    CPU 取樣
docs/               文件
examples/           機器人整合範例
```

## 建置

`.github/workflows/build.yml` 打包上面列出的執行檔，`.github/workflows/ci.yml`
會在每次變更時額外交叉編譯其他平台。`release.yml` 發布有標籤的版本與多架構映像。
手動執行 `nightly.yml` 會發布預先發行版和對應的容器映像。

要在本機重現 release 的建置：

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath \
  -ldflags "-s -w -X golalink/internal/server.Version=1.4.0" \
  -o bin/golalink ./cmd/golalink
```

也可使用 [Linux](build/build-linux.sh)、[macOS](build/build-macos.sh)
和 [Windows](build/build-windows.bat) 的建置腳本。

## 文件

- [設定](docs/configuration.md) —— 每個選項與環境變數
- [來源](docs/sources.md) —— 各來源怎麼解析
- [推薦曲目](docs/recommendations.md) —— 推薦 API 與各推薦來源
- [相容性](docs/compatibility.md) —— Lavalink v4 涵蓋範圍與已知差異
- [第三方](docs/third-party.md) —— 相依套件與其授權

## 致謝

感謝 SocialSisterYi 與 Bilibili API Collect 的貢獻者整理影片資訊、WBI 簽名與 DASH
音訊介面，供 Golalink 整合 Bilibili 時參考。
[原專案](https://github.com/SocialSisterYi/bilibili-API-collect) ·
[watermelon1024 fork 的參考文件](https://github.com/watermelon1024/bilibili-API-collect)

## 授權

GNU General Public License v3.0，全文在 [LICENSE](LICENSE)。
Copyright (C) 2026 Golalink contributors。

GPL 是強 copyleft 授權：如果你散布修改過的 Golalink，就必須把同樣的自由傳下去，
並把對應的原始碼提供給收到的人。原封不動地跑，或只給自己用，就沒有額外義務。
未修改的原始碼公開在 <https://github.com/Golalink-Devs/Golalink>。

第三方相依套件保有自己的授權，都與 GPL 相容；見[第三方](docs/third-party.md)。
