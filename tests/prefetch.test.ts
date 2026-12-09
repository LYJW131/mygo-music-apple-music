// Playback prefetching and browse-ahead warming over amhelper --remote JSONL RPC:
// playing a track prefetches the next track in the queue and warms subsequent
// catalog items without ever issuing legacy wrapper wake RPCs.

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
              nativeSupported: true,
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
  setting: () => "",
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

const { prefetch } = await import("../src/prefetch.ts");
const api = await import("../src/index.ts");

const settle = async () => {
  for (let i = 0; i < 20; i++) await new Promise((r) => setImmediate(r));
};
const tracks = (ids: string[]) =>
  ids.map((id) => ({ id, name: id }) as unknown as Parameters<typeof prefetch>[0][number]);
const album = Array.from({ length: 10 }, (_, i) => String(1000 + i));

test("playing prefetches the next track in queue and never sends legacy wake RPCs", async () => {
  rpcCalls.length = 0;
  prefetch(tracks(album));
  await api.remotePlay({ ids: album, start: 0, position: 0 });
  await settle();

  assert.equal(rpcCalls.filter((x) => x.method === "play").length, 1);
  const prefetched = rpcCalls.filter((x) => x.method === "prefetch");
  assert.equal(prefetched.length, 1);
  assert.equal(prefetched[0].params.trackId, "1001");
  assert.equal(prefetched[0].params.kind, "catalog");
  assert.equal(rpcCalls.filter((x) => x.method === "wake").length, 0);
});

test("browsing stations stays quiet with zero legacy wake pings", async () => {
  rpcCalls.length = 0;
  await api.stations({});
  await settle();
  assert.equal(rpcCalls.filter((x) => x.method === "wake").length, 0);
});
