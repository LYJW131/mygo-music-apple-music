// Wrapper wake and playback prefetching over amhelper --remote JSONL RPC:
// browsing wakes a sleeping remote wrapper, playing suppresses wake calls,
// and playing a track prefetches the next track in the queue.

import assert from "node:assert/strict";
import { mock, test } from "node:test";

const storage = new Map<string, unknown>([
  ["devToken", `e30.${Buffer.from(JSON.stringify({ exp: 4e9 })).toString("base64url")}.sig`],
  ["mediaUserToken", "tok"],
  ["storefront", "us"],
]);
const rpcCalls: { method: string; params: Record<string, any>; at: number }[] = [];

function makeMockHelper(): HostProcess {
  const queue: string[] = [];
  const waiters: ((line: string | null) => void)[] = [];
  const send = (obj: unknown) => {
    const line = JSON.stringify(obj);
    const w = waiters.shift();
    if (w) w(line);
    else queue.push(line);
  };
  return {
    pid: 1,
    write: (text) => {
      for (const raw of text.split("\n")) {
        if (!raw.trim()) continue;
        const req = JSON.parse(raw) as { id: number; method: string; params: Record<string, any> };
        rpcCalls.push({ method: req.method, params: req.params, at: Date.now() });
        if (req.method === "hello") {
          send({
            id: req.id,
            ok: true,
            result: {
              version: "2",
              platform: "linux",
              arch: "amd64",
              localWrapperSupported: false,
              httpPort: 1,
              httpSecret: "s",
            },
          });
        } else if (req.method === "play") {
          send({
            id: req.id,
            ok: true,
            result: { trackId: req.params.trackId, position: 0, duration: 180_000 },
          });
        } else {
          send({ id: req.id, ok: true, result: { ok: true } });
        }
      }
    },
    closeStdin: () => {},
    readLine: () => (queue.length ? Promise.resolve(queue.shift()!) : new Promise((r) => waiters.push(r))),
    wait: () => new Promise<number>(() => {}),
    kill: () => {},
    errorOutput: () => "",
  };
}

(globalThis as { host?: Host }).host = {
  platform: "linux",
  arch: "x64",
  dir: "/plugin",
  dataDir: "/data",
  storage: {
    get: <T>(k: string) => (storage.has(k) ? (structuredClone(storage.get(k)) as T) : undefined),
    set: (k, v) => void storage.set(k, structuredClone(v)),
    remove: (k) => void storage.delete(k),
  },
  setting: (key) => (key === "wrapper" ? "https://wrapper.example" : ""),
  t: (text) => text,
  language: () => "en",
  removeDataDir: () => {},
  openURL: () => {},
  spawn: () => makeMockHelper(),
};

globalThis.fetch = async (input: string | URL | Request) => {
  const url = String(input instanceof Request ? input.url : input);
  if (url.includes("universal-activity-service")) return Response.json({});
  if (url.includes("/v1/me/recent/radio-stations")) return Response.json({ data: [] });
  if (url.includes("/v1/catalog/us/songs")) return Response.json({ data: [] });
  return Response.json({});
};

mock.timers.enable({ apis: ["Date", "setTimeout"], now: Date.parse("2026-11-08T04:00:00Z") });

const { noteAudio } = await import("../src/lossless.ts");
const { prefetch } = await import("../src/prefetch.ts");
const api = await import("../src/index.ts");

const settle = async () => {
  for (let i = 0; i < 20; i++) await new Promise((r) => setImmediate(r));
};
const minutes = async (n: number) => {
  for (let left = n * 60_000; left > 0; left -= 10_000) {
    mock.timers.tick(Math.min(left, 10_000));
    await settle();
  }
};
const wakes = () => rpcCalls.filter((x) => x.method === "wake");
const tracks = (ids: string[]) =>
  ids.map((id) => ({ id, name: id }) as unknown as Parameters<typeof prefetch>[0][number]);
const lossless = () => ({
  audioTraits: ["lossless"],
  extendedAssetUrls: { enhancedHls: "https://aod.example/m.m3u8" },
});

const album = Array.from({ length: 10 }, (_, i) => String(1000 + i));
for (const id of album) noteAudio(id, lossless() as never);

test("browsing wakes the remote wrapper ahead of the first song", async () => {
  await api.stations({});
  await settle();
  assert.equal(wakes().length, 1);
});

test("playing suppresses wrapper wake pings and prefetches the next track in queue", async () => {
  await minutes(2);
  rpcCalls.length = 0;
  prefetch(tracks(album));
  await api.remotePlay({ ids: album, start: 0, position: 0 });
  await settle();

  assert.equal(rpcCalls.filter((x) => x.method === "play").length, 1);
  const prefetched = rpcCalls.filter((x) => x.method === "prefetch");
  assert.equal(prefetched.length, 1);
  assert.equal(prefetched[0].params.trackId, "1001");
  assert.equal(prefetched[0].params.kind, "alac");

  // Browsing while songs are actively playing does not send wake RPCs.
  rpcCalls.length = 0;
  await minutes(3);
  await api.stations({});
  await settle();
  assert.equal(wakes().length, 0);
});

test("after playback stops for 11 minutes, browsing wakes the wrapper again", async () => {
  rpcCalls.length = 0;
  await minutes(11);
  await api.stations({});
  await settle();
  assert.equal(wakes().length, 1);
});
