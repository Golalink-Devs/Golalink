# Golalink

[![ci](https://github.com/Golalink-Devs/Golalink/actions/workflows/ci.yml/badge.svg)](https://github.com/Golalink-Devs/Golalink/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/Golalink-Devs/Golalink?include_prereleases)](https://github.com/Golalink-Devs/Golalink/releases)
[![nightly](https://github.com/Golalink-Devs/Golalink/actions/workflows/nightly.yml/badge.svg)](https://github.com/Golalink-Devs/Golalink/actions/workflows/nightly.yml)
[![container](https://img.shields.io/badge/ghcr.io-golalink-2496ED?logo=docker&logoColor=white)](https://github.com/Golalink-Devs/Golalink/pkgs/container/golalink)
[![licence](https://img.shields.io/github/license/Golalink-Devs/Golalink)](LICENSE)
[![go](https://img.shields.io/github/go-mod/go-version/Golalink-Devs/Golalink)](go.mod)

**English** · [繁體中文](README.zh-TW.md)

A standalone Discord audio node written in Go, speaking the Lavalink v4 REST and
WebSocket protocol.

Golalink talks to Discord's voice gateway itself. Your bot stays on the main
gateway, forwards the `VOICE_STATE_UPDATE` and `VOICE_SERVER_UPDATE` payloads, and
controls playback over the Lavalink API. No Java, no CGO, and no Discord bot
token. FFmpeg and yt-dlp are optional.

## Features

- Lavalink v4 track loading, player and session management, `info` and `stats`.
- Native YouTube, SoundCloud and Bilibili playback. Bilibili uses the DASH audio track.
- Spotify, Deezer and [Apple Music](docs/sources.md#apple-music) metadata, with playback from a matching YouTube track.
- WebSocket events: `ready`, `stats`, `playerUpdate`, track start/end/exception/stuck, voice closed.
- Session resuming, with events buffered while a client is reconnecting.
- 48 kHz stereo Opus at 20 ms per packet: volume, pause, seek, stop, `endTime`, `noReplace`, `userData`.
- Discord voice gateway, UDP transport and DAVE through DisGo.
- MP3, WAV, FLAC at any bit depth, Ogg Vorbis, Ogg Opus, Ogg FLAC, AAC in ADTS or MP4, and Opus in WebM decoded, resampled and Opus-encoded in process.
- Surround tracks of up to eight channels, folded to stereo by the same mix FFmpeg uses.
- All ten standard filters run in process, `timescale` included.
- Lyrics over the LavaLyrics routes, timed, from LRCLIB and from YouTube Music's own catalogue for what it has nothing for.
- [Recommendations](docs/recommendations.md) for autoplay from Spotify, YouTube Music, YouTube, SoundCloud, Deezer and Apple Music, with fallback between them. The bot keeps its queue.
- Prometheus metrics, structured console and file logs, graceful shutdown.

## Install

### Prebuilt binaries

Download the archive for your platform and `checksums.txt` from
[GitHub Releases](https://github.com/Golalink-Devs/Golalink/releases).
For example, on Linux x86-64, replace `VERSION` with the version in the archive name.

```sh
tar -xzf golalink_VERSION_linux_amd64.tar.gz
export GOLALINK_PASSWORD='a-long-random-password'
./golalink_VERSION_linux_amd64/golalink
```

| Platform | Architectures |
|---|---|
| Windows | x86-64 |
| Linux | x86-64, ARM64 |
| macOS | x86-64, Apple silicon |
| Container | `linux/amd64`, `linux/arm64`, `linux/arm/v7`, `linux/ppc64le` |

The [nightly prerelease](https://github.com/Golalink-Devs/Golalink/releases/tag/nightly)
is updated when the nightly workflow is run manually.

### Container

```sh
docker build -t golalink .
docker run -d --name golalink \
  -p 127.0.0.1:2333:2333 \
  -e GOLALINK_PASSWORD=a-long-random-password \
  -v golalink-tools:/app/.tools \
  golalink
```

The release workflows publish to `ghcr.io/golalink-devs/golalink` with the
`latest` tag for releases and the `nightly` tag for manual builds. The image
contains FFmpeg, downloads yt-dlp into the volume on first start, and runs as a
non-root user. The Docker Compose example below uses a read-only filesystem.

### From source

```sh
go build -trimpath -o bin/golalink ./cmd/golalink
```

Go 1.27 or newer is required. See [Requirements](#requirements) for what the
node needs at runtime.

## Requirements

Golalink decodes, filters and Opus-encodes in process, so a running node needs no
external program for the formats it covers. FFmpeg (built with libopus) is the
fall back for the few formats it does not, and is read from `.tools` rather than
from `PATH`, so every node runs the same build whatever a machine happens to have
installed. Container metadata is parsed in process, so there is no probe binary to
install.

Both helpers are optional:

- Without FFmpeg the node starts and plays everything the in-process pipeline
  covers. Only HE-AAC, multichannel AAC, and Vorbis or AAC inside WebM fail to
  load. Naming `none` switches it off and stops it being downloaded.
- YouTube, SoundCloud and Bilibili all have native clients. yt-dlp is optional.
  It is downloaded on first start when `autoDownload` is on.

See [Configuration](docs/configuration.md#media-tools).

## Running it

Every platform follows the same three steps: build or unpack, set a password,
start.

### Windows

```powershell
go build -trimpath -o bin\golalink.exe .\cmd\golalink
$env:GOLALINK_PASSWORD = 'a-long-random-password'
.\bin\golalink.exe
```

### Linux and macOS

```sh
go build -trimpath -o bin/golalink ./cmd/golalink
export GOLALINK_PASSWORD='a-long-random-password'
./bin/golalink
```

On macOS a downloaded FFmpeg is unsigned, so Gatekeeper may refuse to run it. If
that happens, install FFmpeg with Homebrew and point the configuration at it —
`ffmpeg: /opt/homebrew/bin/ffmpeg` — because a bare name only ever means "inside
`.tools`". Naming `none` is also fine, if you do not need those formats.

### Docker

```sh
export GOLALINK_PASSWORD='a-long-random-password'
docker compose up -d
docker compose logs -f
```

Golalink listens on `127.0.0.1:2333` by default. Set
`GOLALINK_ADDRESS=0.0.0.0:2333` to accept remote clients, and put TLS or an
address restriction in front of it before exposing it.

## Configuration

`config.example.yaml` lists every option with a one-line comment. Copy it and
change what you need:

```sh
cp config.example.yaml config.yaml
```

```powershell
Copy-Item config.example.yaml config.yaml
```

Golalink looks for `config.yaml`, `config.yml` or `config.json` in the working
directory when `-config` is not given, so an unpacked release starts with no
arguments. Environment variables always override the file. Field names are
matched strictly: a typo stops startup instead of being silently ignored.

`golalink -check` validates the configuration and the media helpers, then exits
without listening.

[Configuration](docs/configuration.md) documents every option and environment
variable.

For videos that require Bilibili login, set `bilibiliSessdata` or
`GOLALINK_BILIBILI_SESSDATA` to the account's `SESSDATA` cookie value.

Apple Music song, album and artist links and `amsearch:` work without credentials
through iTunes. Catalog playlists require your own Apple Music API developer
token (`appleMusicDeveloperToken` or `GOLALINK_APPLE_MUSIC_DEVELOPER_TOKEN`).
With a token, all Apple Music lookups use the catalog API. Links use the
storefront in the URL; search uses `appleMusicStorefront` (default `US`).
Golalink reads metadata only and never plays audio from Apple.

## Connecting a bot

Use a client that supports the v4.2 voice `channelId`, and point it at Golalink:

```http
Authorization: your-node-password
User-Id: your-discord-bot-user-id
Client-Name: your-client/1.0.0
```

Connect to `/v4/websocket`, read `ready.sessionId`, then load a track:

```http
GET /v4/loadtracks?identifier=ytsearch%3Anever%20gonna%20give%20you%20up
Authorization: your-node-password
```

Take the `encoded` value from one result and send it as `track.encoded` in
`PATCH /v4/sessions/{sessionId}/players/{guildId}`, together with the `voice`
object built from your bot's voice state and voice server events.

To load a Bilibili video, pass a URL such as
`https://www.bilibili.com/video/BV1GJ411x7h7/` as the `identifier`. Append `?p=2`
to select the second part of a multipart video.

Two details trip people up. A search result cannot be used as a single track
`identifier`, so pass the `encoded` value instead. And playback has started when
`TrackStartEvent` arrives, not when the REST call returns.

## Recommendations and autoplay

When a queue runs out, ask for what could come next:

```http
POST /v4/recommendations
Authorization: your-node-password
Content-Type: application/json

{"seedTracks": ["<encoded>"], "excludeTracks": ["<encoded>"], "limit": 5}
```

The answer holds ordinary tracks with an `encoded` value, and says which provider
they came from and why another was skipped. Golalink never queues or plays them by
itself. Send recently played tracks in `excludeTracks` so they do not come back.

It works without credentials through YouTube Music, YouTube, Deezer and
SoundCloud. Spotify restricts its endpoint to approved applications, and Apple
Music needs a developer token. LavaSrc's `sprec:` identifiers fall back to the same
providers when Spotify has no answer. See [Recommendations](docs/recommendations.md) and
the [autoplay example](examples/autoplay/README.md).

## Endpoints

| Endpoint | Purpose |
|---|---|
| `GET /version` | Protocol version |
| `GET /healthz` | Liveness check, no authentication |
| `GET /v4/info` | Enabled sources, version, filters |
| `GET /v4/stats` | Lavalink-shaped statistics |
| `POST /v4/recommendations` | Tracks that follow on from the given ones |
| `GET /v4/recommendations/providers` | Recommendation providers and their health |
| `GET /v4/lyrics` | Lyrics for an encoded track |
| `GET /v4/sessions/{sessionId}/players/{guildId}/track/lyrics` | Lyrics for what a player is on |
| `GET /metrics` | Prometheus metrics, node password required |

`/v4/metrics` serves the same metrics as `/metrics`.

`/healthz` and `/version` are deliberately unauthenticated so a container
orchestrator can probe the process. Everything else needs the node password `/v4/info` and `/v4/stats` also accept the admin key.

## Admin API

Set `adminKey` (or `GOLALINK_ADMIN_KEY`) to enable the `/v4/admin` routes. They
take the admin key in `Authorization`, not the node password, and answer 404
while no key is set. The key must differ from the password.

| Endpoint | Purpose |
|---|---|
| `GET /v4/admin/bots` | Bots (Discord user IDs) with open sessions |
| `POST /v4/admin/bots/{userId}/disconnect` | Close every session of that bot and destroy its players; it may reconnect |
| `GET /v4/admin/suspensions` | Suspended bots |
| `PUT /v4/admin/suspensions/{userId}` | Suspend a bot and disconnect it; body optional: `{"durationSeconds": 3600, "reason": "..."}` |
| `DELETE /v4/admin/suspensions/{userId}` | Lift a suspension |

A suspended bot's WebSocket handshake is refused with 403. A suspension without
`durationSeconds` lasts until it is lifted; suspensions are kept in memory and
cleared by a restart. Disconnected sockets are closed with code 4000, suspended
ones with 4003.

## Project layout

```text
cmd/golalink/       entry point
internal/config/    configuration loading and validation
internal/logging/   console and file logs, startup wordmark
internal/tools/     media helper lookup and downloads
internal/server/    HTTP, WebSocket, sessions, metrics, lyrics routes
internal/player/    playback state, events and cancellation
internal/source/    YouTube, SoundCloud, Bilibili, Spotify, Deezer, Apple Music, HTTP, yt-dlp
internal/audio/     FFmpeg pipeline, filters, Ogg and Opus framing
internal/audio/pure/        in-process decoder, resampler and Opus encoder
internal/audio/dispatch/    chooses between the two audio engines
internal/lyrics/    lyrics providers and the LRC parser
internal/recommend/ recommendation engine: fallback, filtering, cache, circuit breaker
internal/voice/     DisGo and DAVE transport
internal/protocol/  Lavalink JSON types and the track codec
internal/netguard/  outbound URL, DNS and IP restrictions
internal/system/    CPU sampling
docs/               documentation
examples/           integration code for bots
```

## Building

`.github/workflows/build.yml` packages the prebuilt binaries listed above.
`.github/workflows/ci.yml` also cross-compiles for additional targets on every
change. `release.yml` publishes tagged releases and multi-architecture images.
`nightly.yml` publishes a prerelease and image when run manually.

To reproduce a release build locally:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath \
  -ldflags "-s -w -X golalink/internal/server.Version=1.4.0" \
  -o bin/golalink ./cmd/golalink
```

Build scripts are available for [Linux](build/build-linux.sh),
[macOS](build/build-macos.sh), and [Windows](build/build-windows.bat).

## Documentation

- [Configuration](docs/configuration.md) — every option and environment variable
- [Sources](docs/sources.md) — how each source is resolved
- [Recommendations](docs/recommendations.md) — the recommendation API and its providers
- [Compatibility](docs/compatibility.md) — Lavalink v4 coverage and known differences
- [Third-party](docs/third-party.md) — dependencies and their licences

## Acknowledgements

Thanks to SocialSisterYi and the Bilibili API Collect contributors for
documenting the video metadata, WBI signatures, and DASH audio interfaces used
by Golalink's Bilibili integration.
[Original project](https://github.com/SocialSisterYi/bilibili-API-collect) ·
[Documentation in the watermelon1024 fork](https://github.com/watermelon1024/bilibili-API-collect)

## Licence

GNU General Public License v3.0, full text in [LICENSE](LICENSE).
Copyright (C) 2026 Golalink contributors.

The GPL is a strong copyleft licence: if you distribute a modified Golalink, you
have to pass the same freedoms on and make the corresponding source available to
whoever receives it. Running it unmodified, or only for yourself, carries no
extra obligation. The unmodified source is public at
<https://github.com/Golalink-Devs/Golalink>.

Third-party dependencies keep their own licences, which are compatible with the
GPL; see [Third-party](docs/third-party.md).
