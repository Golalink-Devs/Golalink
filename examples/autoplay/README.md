# Autoplay example

`autoplay.mjs` is a small helper without dependencies that turns
[`POST /v4/recommendations`](../../docs/recommendations.md) into autoplay. It
remembers what each guild played, sends the latest tracks as seeds and the rest
as exclusions, and stops after a number of automatic tracks that nobody asked for.

Golalink never queues or starts anything by itself. The bot calls `next()` when
its queue runs out and does what it likes with the answer.

## With lavalink-client

Written against [lavalink-client](https://github.com/Tomato6966/lavalink-client)
2.11, whose `onEmptyQueue.autoPlayFunction` runs when the queue is empty and keeps
playing if tracks were added.

```js
import { LavalinkManager } from "lavalink-client";
import { Autoplay } from "./autoplay.mjs";

const autoplay = new Autoplay({
  url: "http://127.0.0.1:2333",
  password: process.env.GOLALINK_PASSWORD,
});

client.lavalink = new LavalinkManager({
  nodes: [{ id: "golalink", host: "127.0.0.1", port: 2333, authorization: process.env.GOLALINK_PASSWORD }],
  sendToShard: (guildId, payload) => client.guilds.cache.get(guildId)?.shard?.send(payload),
  client: { id: process.env.CLIENT_ID },
  playerOptions: {
    onEmptyQueue: {
      destroyAfterMs: 60_000,
      autoPlayFunction: async (player) => {
        // Off until a server turns it on, for example with an /autoplay command
        // that calls player.setData("autoplay", true).
        if (!player.getData("autoplay")) return;
        try {
          const tracks = await autoplay.next(player.guildId);
          await player.queue.add(tracks.map((t) => client.lavalink.utils.buildTrack(t, client.user)));
        } catch (error) {
          console.error("autoplay:", error.message); // the queue just ends
        }
      },
    },
  },
});

client.lavalink.on("trackStart", (player, track) => {
  if (track?.encoded) autoplay.remember(player.guildId, track.encoded);
});
client.lavalink.on("playerDestroy", (player) => autoplay.forget(player.guildId));
```

Call `autoplay.userQueued(guildId)` in the `/play` command.

## With any other client

Do the same three things wherever the client reports them:

1. On `TrackStartEvent`, `remember(guildId, track.encoded)`.
2. On `TrackEndEvent` with the reason `finished` or `loadFailed` and an empty
   queue, `await next(guildId)`. Do not do it for `stopped`, `replaced` or
   `cleanup`: somebody chose to end that track.
3. Send the `encoded` value of the result in `PATCH /v4/sessions/{sessionId}/players/{guildId}`.

## Tests

```sh
node --test examples/autoplay/autoplay.test.mjs
```
