// Browsing pages (home, charts, album, artist, playlist, liked, search,
// stations) record track origins and audioTraits for remote playback while
// keeping background fetches quiet on the wrapper.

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
            result: { trackId: req.params.trackId, position: 0, duration: 200_000 },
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
  spawn: (program) => {
    if (!program.includes("amhelper")) throw new Error("no such program");
    return makeMockHelper();
  },
};

const song = (id: string) => ({
  id,
  type: "songs",
  attributes: {
    name: `Song ${id}`,
    durationInMillis: 200_000,
    playParams: { id, kind: "song" },
    audioTraits: ["lossless"],
    extendedAssetUrls: { enhancedHls: `https://aod.itunes.apple.com/${id}.m3u8` },
  },
});
const songs = (from: number, n: number) => Array.from({ length: n }, (_, i) => song(String(from + i)));
const ids = (from: number, n: number) => Array.from({ length: n }, (_, i) => String(from + i));

let stationBatch = 0;
const apple: [RegExp, (u: URL) => unknown][] = [
  [/^\/v1\/catalog\/us\/charts$/, () => ({ results: { songs: [{ name: "Top Songs", data: songs(1000, 10) }] } })],
  [/^\/v1\/me\/recommendations$/, () => ({ data: [] })],
  [/^\/v1\/me\/recent\/played\/tracks$/, () => ({ data: songs(1100, 10) })],
  [
    /^\/v1\/catalog\/us\/albums\/(\d+)$/,
    (u) => {
      const id = u.pathname.split("/").pop()!;
      const from = id === "800" ? 1200 : 1500;
      if (u.searchParams.get("relate")) return { data: [{ id, type: "albums" }] };
      return {
        data: [{ id, type: "albums", attributes: { name: id }, relationships: { tracks: { data: songs(from, 10) } } }],
      };
    },
  ],
  [
    /^\/v1\/catalog\/us\/playlists\/pl\.1$/,
    () => ({
      data: [
        {
          id: "pl.1",
          type: "playlists",
          attributes: { name: "P" },
          relationships: { tracks: { data: songs(1400, 10) } },
        },
      ],
    }),
  ],
  [/^\/v1\/me\/library\/songs$/, () => ({ data: songs(1600, 10) })],
  [/^\/v1\/me\/library\/playlists$/, () => ({ data: [] })],
  [
    /^\/v1\/me\/library\/playlists\/p\.fav$/,
    () => ({ data: [{ id: "p.fav", type: "library-playlists", attributes: { name: "Fav" } }] }),
  ],
  [/^\/v1\/me\/library\/playlists\/p\.fav\/tracks$/, () => ({ data: songs(1600, 5) })],
  [/^\/v1\/me\/recent\/radio-stations$/, () => ({ data: [] })],
  [/^\/v1\/catalog\/us\/stations\/ra\.1\/next-tracks$/, () => ({ data: songs(3000 + stationBatch++ * 10, 10) })],
  [
    /^\/v1\/catalog\/us\/songs$/,
    (u) => ({ data: (u.searchParams.get("ids") ?? "").split(",").filter(Boolean).map(song) }),
  ],
  [/^\/v1\/catalog\/us\/songs\/(\d+)$/, (u) => ({ data: [song(u.pathname.split("/").pop()!)] })],
  [/^\/v1\/me\/ratings\/songs$/, () => ({ data: [] })],
];

globalThis.fetch = async (input: string | URL | Request) => {
  const url = new URL(String(input instanceof Request ? input.url : input));
  if (url.hostname === "universal-activity-service.itunes.apple.com") return Response.json({});
  for (const [re, answer] of apple) {
    if (re.test(url.pathname)) return Response.json(answer(url));
  }
  return Response.json({});
};

mock.timers.enable({ apis: ["Date", "setTimeout"], now: Date.parse("2026-11-08T04:00:00Z") });

const { liked } = await import("../src/library.ts");
const { libraryPlaylist } = await import("../src/pages.ts");
const { originOf } = await import("../src/prefetch.ts");
const { stations } = await import("../src/stations.ts");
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

test("album and playlist pages attach origin and pass enhancedHls directly to amhelper play", async () => {
  await api.album({ id: "800" });
  await settle();
  assert.deepEqual(originOf("1200")?.ids, { "album-adam-id": "800" });

  rpcCalls.length = 0;
  await api.remotePlay({ ids: ids(1200, 10), start: 0, position: 0 });
  await settle();
  const playCall = rpcCalls.find((c) => c.method === "play")!;
  assert.equal(playCall.params.trackId, "1200");
  assert.equal(playCall.params.kind, "alac");
  assert.equal(playCall.params.enhancedHls, "https://aod.itunes.apple.com/1200.m3u8");
  const pre = rpcCalls.find((c) => c.method === "prefetch")!;
  assert.equal(pre.params.trackId, "1201");
  assert.equal(pre.params.enhancedHls, "https://aod.itunes.apple.com/1201.m3u8");
});

test("fetched in the background, nothing wakes the wrapper", async () => {
  await minutes(11);
  rpcCalls.length = 0;
  await liked({ offset: 0 }, true);
  await libraryPlaylist("p.fav", true);
  await stations(undefined, true);
  await settle();
  assert.equal(rpcCalls.filter((c) => c.method === "wake").length, 0);
});

test("lyrics during playback keep the wrapper asleep while browsing", async () => {
  await minutes(11);
  rpcCalls.length = 0;
  await api.stations({});
  await settle();
  assert.equal(rpcCalls.filter((c) => c.method === "wake").length, 1);
  await api.lyrics({ id: "1200" });
  rpcCalls.length = 0;
  await minutes(4);
  await api.home({});
  await settle();
  assert.equal(rpcCalls.filter((c) => c.method === "wake").length, 0);
});
