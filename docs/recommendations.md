# Recommendations

`POST /v4/recommendations` answers with tracks that follow on from the ones you
name. It is a Golalink extension: Lavalink has no such route, and nothing about
the Lavalink routes changes because of it.

The node only suggests. It does not read your queue, start playback or remember
what a guild played. A bot that wants autoplay asks when its queue is empty and
queues what it likes; see the [autoplay example](../examples/autoplay/README.md).

## Request

```http
POST /v4/recommendations
Authorization: your-node-password
Content-Type: application/json
```

```json
{
  "seedTracks": ["QAAA..."],
  "excludeTracks": ["QAAA...", "QAAA..."],
  "limit": 10,
  "providers": ["spotify", "youtubemusic"],
  "fallback": true,
  "maxPerArtist": 2
}
```

| Field | Default | Meaning |
|---|---|---|
| `seedTracks` | required | 1 to `maxSeeds` (5) encoded tracks, from any source and any v4 node |
| `excludeTracks` | none | Up to 500 encoded tracks that must not come back, such as the ones recently played |
| `limit` | `defaultLimit` (10) | 1 to `maxLimit` (50). Fewer tracks may be returned |
| `providers` | by seed | Providers to try first, in order |
| `fallback` | `true` | Also try every other enabled provider until `limit` is reached |
| `maxPerArtist` | 2 | Most tracks by one artist, seeds included |

Without `providers`, the first choice is whatever shares a source with the seeds:
a Deezer seed asks Deezer, a YouTube seed asks YouTube Music and then YouTube. With
`fallback: false` nothing beyond that first choice, or beyond the `providers` you
listed, is asked.

## Response

```json
{
  "tracks": [
    {
      "encoded": "QAAA...",
      "info": { "identifier": "eYuUAGXN0KM", "title": "Take Me to Your Heart", "sourceName": "youtube" },
      "pluginInfo": {
        "recommendation": { "provider": "youtubemusic", "strategy": "music-radio", "rank": 1, "fallback": true }
      },
      "userData": {}
    }
  ],
  "provider": "youtubemusic",
  "fallback": { "enabled": true, "used": true, "from": "spotify", "reason": "unavailable" },
  "attempts": [
    {
      "provider": "spotify", "status": "unavailable", "received": 0, "accepted": 0, "cached": false,
      "message": "Spotify does not allow this application to use its recommendations endpoint (HTTP 403); ...",
      "retryAfterSeconds": 600, "durationMs": 184
    },
    {
      "provider": "youtubemusic", "status": "ok", "strategy": "music-radio",
      "received": 49, "accepted": 10, "cached": false, "durationMs": 778
    }
  ]
}
```

Tracks are ordinary Lavalink tracks (`info` is shortened above). `rank` is the
track's place in the provider's own list. `provider` at the top level supplied the
first track. `fallback.reason` is the first provider's status, or
`insufficientResults` when it answered with too few tracks that were new.

| Attempt status | Meaning |
|---|---|
| `ok` | The provider returned tracks. `message` is set if some seeds failed |
| `empty` | It had nothing for these seeds |
| `noMatch` | None of the seeds could be identified in its catalogue |
| `unavailable` | Not configured, or the service refused these credentials |
| `disabled` | Switched off in the configuration but named in `providers` |
| `rateLimited` | The service asked for a rest; see `retryAfterSeconds` |
| `circuitOpen` | Resting after repeated failures; see `retryAfterSeconds` |
| `timeout`, `error` | The call failed |

**Finding nothing is `200` with an empty `tracks`**, and `attempts` says why.

| HTTP status | When |
|---|---|
| `400` | Invalid JSON, an undecodable track (named by index), a value out of range, an unknown provider |
| `401` | Wrong node password |
| `501` | `recommendations.enabled` is `false` |
| `503` | The node is shutting down |

## Providers

`GET /v4/recommendations/providers` lists them in priority order with `enabled`,
`available`, `status`, `message` and `retryAfterSeconds`, without calling any.

Each provider returns only what the service itself recommends. Search is used for
one thing, finding a seed from another source, and its result must match the
seed's title, artist and length, so a remix, cover or live take does not stand in
for the original. If nothing matches, the provider reports
`noMatch`; search results are never passed off as recommendations.

| Provider | What is asked | `strategy` | Needs |
|---|---|---|---|
| `spotify` | `GET /v1/recommendations`, up to 5 seeds per call | `seed-tracks` | Client id and secret, and Spotify's approval |
| `youtubemusic` | The radio YouTube Music builds from a song (`RDAMVM…`) | `music-radio` | `youtubeNative` |
| `youtube` | The Mix YouTube builds from a video (`RD…`) | `video-mix` | `youtubeNative` |
| `soundcloud` | `/tracks/{id}/related` | `related-tracks` | `soundcloudNative` |
| `deezer` | `/artist/{id}/radio` | `artist-radio` | Nothing |
| `applemusic` | Views `similar-artists` and `top-songs` | `similar-artists-top-songs` | `appleMusicDeveloperToken` |

### Limits worth knowing

Checked against documentation and live services on 2027-01-02.

- **Spotify** marks the endpoint deprecated and
  [restricted it on 2024-11-27](https://developer.spotify.com/blog/2024-11-27-changes-to-the-web-api).
  Applications registered since then, and older ones that had no extended access,
  are refused. A user refresh token does not change this. Golalink asks, reports a
  `403` or `404` as `unavailable`, and tries again after ten minutes. Most
  installations should expect Spotify seeds to be answered by a fallback.
- **YouTube and YouTube Music** have no official API for radios. The provider uses
  the same InnerTube interface as the native source, without an account, and can
  break when YouTube changes it.
- **SoundCloud** is read through the public `api-v2` the native source already
  uses, not the OAuth API, so it carries the same risk. Uploads are listed under
  the uploader's name.
- **Deezer** has no radio for a single track in its public API, only for an artist.
  All seeds by one artist therefore give much the same list.
- **Apple Music** has no endpoint that recommends songs for a song.
  `/v1/me/recommendations` describes one listener and needs their user token, and a
  song's `station` does not list its tracks. Golalink combines the two catalog views
  Apple does offer, and the strategy name says so. This provider has been tested
  against mocked responses only, because no developer token was available.
- Tracks from Spotify, Deezer and Apple Music are metadata. As with any track from
  those sources, a matching YouTube track is what plays.

Each service's terms apply to what you do with its data.

## Filtering

Seeds and `excludeTracks` never come back, and neither does a track already in the
answer. Two tracks are the same when any of these holds:

- the source and identifier are equal;
- the ISRC is equal;
- artist and title are equal after clean-up, and the lengths are within 20 seconds
  or unknown.

Clean-up drops `(Official Video)`, `[4K Remaster]`, `feat. …`, `- Topic` and `VEVO`,
letter case, accents and width, and reads `Artist - Title` uploads from unrelated
channels. Remixes, live takes, covers and re-recordings stay separate. Radio edits
and extended versions count as the same song whatever their length.

What is left keeps the provider's order, minus tracks beyond `maxPerArtist`. Seeds
count towards that limit, so a bot that asks for one track at a time and sends its
last few as seeds does not get stuck on one artist. With
several seeds, the lists are interleaved so that each seed has a say.

**Loops.** Providers tend to recommend in circles: A suggests B, and B suggests A.
The node holds no history, so send what you played in `excludeTracks`; because
identity does not depend on the source, a song cannot return through another
provider. When everything has been played the answer is empty rather than a repeat.

## Reliability

- Each provider is asked at most once per request, one after the other. A provider
  call may take `providerTimeoutSeconds` and the request `requestTimeoutSeconds`.
  When time runs out, what was found so far is returned.
- At most `maxConcurrent` provider calls run at once on the node. Identical calls
  are shared, and a call is cancelled once every client waiting for it has gone.
- A `429` rests the provider for its `Retry-After`, in seconds or as a date, up to an
  hour; without one, for 30 seconds.
- After `failureThreshold` failures in a row a provider rests for
  `cooldownSeconds`. Then a single call tests it.
- Answers are kept in memory for `cacheTtlSeconds`, at most `cacheEntries` of them,
  and never written to disk. Keep the time short: the services allow temporary
  caching only.
- The engine logs the provider, status and timing. Seeds, encoded tracks, provider
  URLs and credentials are left out.

[Configuration](configuration.md#recommendations) lists every setting.

## Spotify identifiers on `loadtracks`

`sprec:` and `spprev:` are [documented with the sources](sources.md#sprec-and-spprev).
`sprec:` asks Spotify first and then falls back to the providers above. This route
offers more: exclusions, a provider order, and a report of every attempt.
