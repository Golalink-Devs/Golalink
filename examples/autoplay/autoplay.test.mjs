// Run with: node --test examples/autoplay/autoplay.test.mjs
import assert from "node:assert/strict";
import { test } from "node:test";

import { Autoplay } from "./autoplay.mjs";

function setup(options = {}, reply = (body) => ({ tracks: [{ encoded: `after-${body.seedTracks[0]}` }] })) {
  const requests = [];
  const autoplay = new Autoplay({
    url: "http://node:2333/",
    password: "pw",
    ...options,
    fetch: async (url, init) => {
      const body = JSON.parse(init.body);
      requests.push({ url, headers: init.headers, body });
      const answer = reply(body);
      return { ok: !answer.message, status: 400, json: async () => answer };
    },
  });
  return { autoplay, requests };
}

test("recent tracks become seeds and history is excluded", async () => {
  const { autoplay, requests } = setup({ seeds: 2, historySize: 3, providers: ["deezer"] });
  for (const t of ["a", "b", "c", "b", "d"]) autoplay.remember("1", t);
  autoplay.remember("2", "other guild");
  assert.deepEqual(await autoplay.next("1", 2), [{ encoded: "after-d" }]);
  assert.equal(requests[0].url, "http://node:2333/v4/recommendations");
  assert.equal(requests[0].headers.Authorization, "pw");
  assert.deepEqual(requests[0].body, { seedTracks: ["d", "b"], excludeTracks: ["c", "b", "d"], limit: 2, providers: ["deezer"] });
});

test("nothing is asked before anything has played", async () => {
  const { autoplay, requests } = setup();
  assert.deepEqual(await autoplay.next("1"), []);
  autoplay.remember("1", "a");
  autoplay.forget("1");
  assert.deepEqual(await autoplay.next("1"), []);
  assert.equal(requests.length, 0);
});

test("autoplay stops until a person queues something", async () => {
  const { autoplay } = setup({ maxInARow: 2 });
  autoplay.remember("1", "a");
  assert.equal((await autoplay.next("1")).length, 1);
  assert.equal((await autoplay.next("1")).length, 1);
  assert.deepEqual(await autoplay.next("1"), []);
  autoplay.userQueued("1");
  assert.equal((await autoplay.next("1")).length, 1);
});

test("a refused request says why", async () => {
  const { autoplay } = setup({}, () => ({ message: "limit must be 1..50" }));
  autoplay.remember("1", "a");
  await assert.rejects(autoplay.next("1"), /limit must be 1\.\.50/);
});
