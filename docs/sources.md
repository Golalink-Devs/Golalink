# Sources

Golalink resolves a `loadtracks` identifier through the first source that claims
it. YouTube, SoundCloud and Bilibili have native clients. Spotify, Deezer
and Apple Music supply metadata only: the track is then matched to a YouTube source
and played from there.

## Identifiers

| Identifier | Source |
|---|---|
| `ytsearch:<query>` | YouTube search |
| `ytmsearch:<query>` | YouTube Music search |
| `scsearch:<query>` | SoundCloud search |
| `spsearch:<query>` | Spotify search |
| `amsearch:<query>` | Apple Music song search |
| `sprec:<seeds>` | Spotify recommendations; [restricted by Spotify](#sprec-and-spprev) |
| `spprev:<Spotify identifier>` | The 30 second previews of any other Spotify identifier |
| `https://www.youtube.com/watch?v=<id>` | YouTube |
| `https://soundcloud.com/...` | SoundCloud |
| Bilibili `/video/` links, bare BV IDs, and `https://b23.tv/<code>` | Bilibili video |
| `https://open.spotify.com/...` | Spotify |
| `https://www.deezer.com/...` | Deezer |
| `https://music.apple.com/<country>/...` | Apple Music song, album, playlist or artist |
| any other `http(s)://` | Direct HTTP stream |

`spsearch:`, `sprec:` and `spprev:` exist; `sptrack:`, `spalbum:`, `spplaylist:` and
`spartist:` do not. A bare 11-character YouTube video ID is accepted.

## YouTube

Resolution uses a native InnerTube client: plain HTTPS `POST` requests to
`youtubei.googleapis.com`, with all client identity in the request body. Search,
single videos, playlists and mixes are all covered, and no JavaScript runtime and
no player script are involved.

Playlists are read through `browse` with continuation tokens, page by page. Both
item shapes YouTube currently alternates between are parsed, and both
continuation shapes are followed. Duplicates across pages are removed, and if a
continuation fails the pages already fetched are kept rather than the whole load
failing. `maxPlaylistTracks` truncates the result and sets `pluginInfo.truncated`.

The audio URL is short-lived, so it is resolved at playback time and never cached
as a playable URL.

**Formats.** The usable YouTube format is the muxed progressive one, about
128 kbps AAC, and the audio track is taken out of it while it plays. The
audio-only adaptive formats can require a proof-of-origin token or SABR. SABR
and player signature deciphering are not implemented in the native client;
yt-dlp can be used as a fallback when native clients cannot produce a direct URL.

**Login.** The optional [Android VR device login](configuration.md#sources)
uses the same type of OAuth flow as Lavalink's YouTube source. When enabled,
Golalink tries the signed-in Android VR client first and refreshes its access
token automatically. TV refresh tokens and yt-dlp do not use this VR login.

**PO token.** When [`youtubePoToken` and `youtubeVisitorData`](configuration.md#sources)
are set, every native `player` request carries the token in
`serviceIntegrityDimensions.poToken` and the visitor data in
`context.client.visitorData` and `X-Goog-Visitor-Id`, and the resolved stream URL
carries the token as `pot`. The yt-dlp fallback receives the same pair through
`--extractor-args` as the `web` and `mweb` `gvs` and `player` tokens, with
`visitor_data` and `player_skip=webpage,configs`.

**Client versions.** YouTube rejects older InnerTube client versions as they age,
so the native client tries its configured clients in turn and reports each
client's reason if all of them fail. `youtubeClientVersion` overrides the
ANDROID client version.

**Search with no results.** YouTube matches multi-word queries strictly, so a rare
title can return nothing at all. When that happens the query is retried with
simplified variants, in order: the query itself, then with bracketed parts and
filler words such as `audio`, `lyrics`, `official`, `mv` or `cover` removed, then
the longer half of a `-` separated title, then the first eight words. At most
three variants are tried, each only after the previous one returned nothing.
`ytmsearch:` uses the same logic.

## YouTube Music

`ytmsearch:` calls the YouTube Music host with the `WEB_REMIX` client and a songs
filter, and parses `musicResponsiveListItemRenderer` entries. Rows that are not
tracks, such as albums and artists, are discarded. If the music search fails, it
falls back to an ordinary YouTube search. Only the search step uses the music
host; the resulting video IDs are played through the normal path.

## SoundCloud

A native client against the public `api-v2` endpoints, with no account and no API
key. Track search reads `/search/tracks`, single tracks read `/tracks/{id}`, and
links are normalised through `/resolve`.

Each track lists media transcodings, and the protocol is read from the transcoding
`format` object rather than the top-level field, which is empty. A progressive MP3
is preferred, because it can be read straight from a pipe and no HLS handling is
needed. The CDN URL is time limited, so it is resolved again at every playback
start and never cached.

Sets are the awkward case: `/resolve` fills in only a few of the entries and
leaves the rest as stubs with just a kind and an ID. Each stub is fetched
individually, a few at a time, so a set resolves completely.

**Client id.** The API needs a `client_id`, which is scraped from the JavaScript
bundles the site references. Only the first 64 KiB of each bundle is fetched, and
the id is cached for `soundcloudClientIdTtlSeconds`, after which it is scraped
again; a `401` or `403` also drops the cached id. A full bundle download costs tens
of seconds, which is why the head-only read is used. The front page occasionally
serves a stub without any bundle, in which case `/discover` is tried before giving
up. Setting `soundcloudClientId` skips scraping entirely.

## Bilibili

Public user-uploaded videos can be loaded by BV ID, a `/video/BV…` or
`/video/av…` URL, or a `b23.tv` short link to one of those URLs. Use `?p=2` on a
video URL to select the second part. The default is the first part.

Golalink reads the video metadata and part CID through the WBI view endpoint
when loading the track. At playback it signs a WBI play URL request and selects
the highest-bandwidth stream in `dash.audio` with a usable HTTPS URL. The CDN
request includes the video referer and uses byte ranges. Public videos can play
anonymously. Set [`bilibiliSessdata`](configuration.md#sources) to use an account
session for video access. The session cookie is sent only to the HTTPS Bilibili
API. Native playback works with yt-dlp disabled.

The implementation follows Bilibili API Collect documentation by SocialSisterYi
and contributors, as available in the watermelon1024 fork.
[Video metadata](https://github.com/watermelon1024/bilibili-API-collect/blob/master/docs/video/info.md) ·
[WBI signatures](https://github.com/watermelon1024/bilibili-API-collect/blob/master/docs/misc/sign/wbi.md) ·
[DASH stream URLs](https://github.com/watermelon1024/bilibili-API-collect/blob/master/docs/video/videostream_url.md)

## Spotify

Spotify is used for metadata. The API is called with Client Credentials, and a
user refresh token is optional. Tracks, albums, playlists, artists and search are
supported.

Playlists are read from `/items` first and `/tracks` second, because newly created
Spotify applications are only allowed the newer endpoint while older ones are only
allowed the older one; both are tried once and both reasons are reported if both
fail. Albums and playlists are paginated up to six pages, so 600 playlist tracks
and 300 album tracks; local files and podcast episodes inside a playlist are
skipped. `spotify:artist:ID` and artist URLs read `/artists/{id}` and then
`/artists/{id}/top-tracks`, returning `loadType: playlist` with
`pluginInfo.type: artist`.

Generated playlists whose ID begins with `37i9dQZ` cannot be read with client
credentials. They are refused immediately with an explanation and no request is
sent. A user refresh token bypasses that check.

**Playback is a mirror.** A Spotify track is not downloaded or decrypted. Its
title, artist and duration are matched against a YouTube search, using the query
form `author - title audio`, and the YouTube audio is what plays. Title and artist
similarity plus a duration window decide the match, and a track with no acceptable
match fails with an explicit error rather than playing the wrong thing.

### sprec and spprev

Both prefixes come from LavaSrc. Earlier versions of this page described them as
"generated playlists", which they never were, and the node answered them with
`empty`.

`sprec:` asks Spotify's recommendations endpoint and returns a playlist named
`Spotify Recommendations` with `pluginInfo.type: recommendations`.

| Form | Seeds |
|---|---|
| `sprec:<track id>[,<track id>…]` | Tracks |
| `sprec:seed_tracks=…&seed_artists=…&seed_genres=…` | The endpoint's own [query parameters](https://developer.spotify.com/documentation/web-api/reference/get-recommendations), including `limit`, `market` and `min_`, `max_` and `target_` attributes |
| `sprec:mix:track:<id>`, `sprec:mix:artist:<id>` | One track or artist |
| `sprec:mix:isrc:<isrc>` | The track with that ISRC |
| `sprec:mix:album:<id>` | The first five tracks of the album |

At most five seeds are accepted in total. LavaSrc answers `mix:` from a private
Spotify endpoint with a token taken from the web player. Golalink does not use
private endpoints, so the same seeds go to the official one and the tracks differ.

Spotify [restricted this endpoint](https://developer.spotify.com/blog/2024-11-27-changes-to-the-web-api)
in November 2024, and most applications are refused; a refresh token does not
help. The endpoint is then left alone for ten minutes, or after a rate limit until
`Retry-After` has passed.

When Spotify refuses, fails or has nothing, the seeds go to the other
[recommendation providers](recommendations.md#providers) instead, so a client using
LavaSrc identifiers gets an answer without changing anything. The playlist is then
named `Recommendations`, and its `pluginInfo` has the `provider` and a `fallback`
with the `reason`. Tracks may come from YouTube, Deezer, SoundCloud or Apple Music.
An artist is represented by one of their songs.

Spotify's own error, or `empty`, is returned instead when:

- the query has genres or `min_`, `max_` or `target_` attributes, which no other
  service can honour;
- the seeds cannot be looked up. Apart from `mix:isrc:`, that takes Spotify
  credentials;
- no other provider has an answer, or `recommendations.enabled` is `false`.

`spprev:` goes in front of any other Spotify identifier, for example
`spprev:https://open.spotify.com/track/<id>`, `spprev:spsearch:<query>` or
`spprev:sprec:<id>`. The tracks are 30 seconds long, carry
`pluginInfo.isPreview: true` and `previewUrl`, and play Spotify's own clip instead
of a YouTube match. `spprev:sprec:` has no fallback, as only Spotify has its clips. The clip address is part of `encoded`, in LavaSrc's layout.
Spotify has deprecated previews and leaves them out for many applications. Tracks
without one are dropped and counted in `pluginInfo.withoutPreview`, and a load with
none left returns an error. Spotify's policy forbids offering previews as a
standalone service.

## Deezer

Deezer is also metadata only, read from the public API without credentials. Both
pagination shapes are supported: albums nest their tracks under `tracks`, while
playlists use a flat `data` array with an absolute `next` link, which is only
followed when its host matches the configured endpoint.

`dzsearch:` and `dzisrc:` are refused with an explanation. Deezer's public search
returns a result count with an empty data array when there is no account, so
sending the request would only produce a confusing empty result. `link.deezer.com`
short links are not expanded either; use a full `deezer.com` URL.

Nothing on Deezer is streamed or decrypted. Upstream LavaSrc requires an `arl`
cookie and a master decryption key for that, and this project does not do it on
purpose. Like Spotify, a Deezer item is matched to a YouTube source.

## Apple Music

The `applemusic` source reads metadata only. At playback, Golalink matches
the title, artist and duration to a YouTube result, just as it does for Spotify.
It never fetches Apple audio, even a preview, or handles Apple DRM.

Use the following paths on `https://music.apple.com`. The two-letter storefront
`{cc}` in a link always takes precedence over the search default.

| Identifier | Result |
|---|---|
| `/{cc}/song/{slug}/{id}` or `/{cc}/song/{id}` | One track |
| `/{cc}/album/{slug}/{id}?i={trackId}` | Only the selected song, not the whole album |
| `/{cc}/album/{slug}/{id}` | Album tracks in order |
| `/{cc}/artist/{slug}/{id}` | Artist's top tracks |
| `/{cc}/playlist/{slug}/pl.…` | Catalog playlist; requires a developer token |
| `amsearch:<query>` | Songs in `appleMusicStorefront` (default `US`) |

Without credentials, Golalink uses the public iTunes Search and Lookup APIs.
They return a single result set, not a paginated catalog. For an artist, the
songs are those returned by iTunes in storefront order, which can differ from
Apple Music's top songs. A playlist link fails with a configuration error.

Set [`appleMusicDeveloperToken`](configuration.md#sources) to your own Apple
Music API developer token to use the catalog for all lookups, including
playlists and the artist's `top-songs` view. Golalink follows catalog pages
only on the API origin. It skips music videos and other non-song entries.
`searchResults` limits searches; `maxPlaylistTracks` limits albums, playlists
and artist lists. These lists return `loadType: playlist`, with `pluginInfo.type`
set to `album`, `playlist` or `artist` and `pluginInfo.truncated` reporting
whether the list was cut short. Tracks report `playbackSource: youtube-search-match`.

## Direct HTTP streams

Any other `http(s)://` URL is fetched by Go's HTTP client and handed to the audio
pipeline, which decodes it in process when the container is one it covers and
falls back to FFmpeg when it is not. There is no manifest handling: an HLS or DASH
URL, a DRM-protected stream or member-only content will not work, and a URL that
points at a playlist rather than a single media stream is not expanded.

Because Go fetches the body and pipes it onwards, FFmpeg never receives a URL or a
file path and cannot be pointed at the local filesystem. `allowPrivateNetworks`
decides whether private and special addresses may be reached, and every dial and
redirect is re-checked.

Seeking inside such a stream works by decoding from the beginning up to the target
position, which can be slow for a long file.

## yt-dlp

yt-dlp is a fallback, not a dependency. It is used for SoundCloud when the native
path fails, and for the generic extractors that have no native client here, such as
Bandcamp. It runs with `--ignore-config`, no download, and a socket timeout, and it
is pointed at Node.js as a JavaScript runtime when Node.js is on `PATH`.

Set `ytDlpEnabled: false` and Golalink will not start another process for
resolution. YouTube, SoundCloud and Bilibili use their native clients.

## Playback robustness

Media CDNs rate limit, expire URLs and drop connections, so the read path is built
for it rather than assuming a clean stream.

Opening a stream retries with up to three attempts. A `403`, `404`, `410`, `429`
or any `5xx` is treated as retryable and the track is resolved again to get a fresh
URL; `401` and `400` are permanent and fail immediately.

Once playing, a dropped connection is continued rather than ending the track: the
body asks for `bytes=<bytes already delivered>-` and can do so up to three times,
waiting 250 ms, then 500 ms, then 750 ms. Bytes already read are always delivered
first, so a failure at the very start still fails quickly. If the source ignores
the range and returns the whole stream, the already-delivered prefix is discarded so
the bytes stay contiguous. If every attempt fails, the original read error is what
the client sees.

If a server sends a complete `206 Partial Content` segment that ends before the
end of the file, the next byte range is requested immediately. These requests
do not use up the retries for dropped connections.

A URL that expires in the middle of a track is not re-resolved by the continuation
path, so that track fails. Playback fetches always send `Range: bytes=0-`; the
probe used while loading deliberately does not.

If playback startup or reading the next frame takes more than ten seconds, the
player cancels the media request and decoder and emits `TrackStuckEvent`. This
applies to both the in-process decoder and FFmpeg. The watchdog is idle while
the player is waiting to unpause.
