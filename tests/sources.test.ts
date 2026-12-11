// Browsing pages (album, playlist, liked, stations) via amhelper AMP RPCs
// record track origins for remote playback while keeping background fetches quiet.

import assert from "node:assert/strict";
import { mock, test } from "node:test";

const storage = new Map<string, unknown>([
  ["mediaUserToken", "tok"],
  ["storefront", "us"],
]);
const rpcCalls: { method: string; params: Record<string, any>; at: number }[] = [];

const song = (id: string) => ({
  id,
  name: `Song ${id}`,
  artistName: "Artist",
  albumName: "Album",
  duration: 200_000,
  unavailable: false,
});
const songs = (from: number, n: number) => Array.from({ length: n }, (_, i) => song(String(from + i)));
const ids = (from: number, n: number) => Array.from({ length: n }, (_, i) => String(from + i));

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
        switch (req.method) {
          case "hello":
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
            break;
          case "play":
            send({
              id: req.id,
              ok: true,
              result: { trackId: req.params.trackId, position: 0, duration: 200_000 },
            });
            break;
          case "ampAlbum": {
            const id = String(req.params.id);
            const from = id === "800" ? 1200 : 1500;
            send({
              id: req.id,
              ok: true,
              result: { album: { id, name: id, saved: false }, tracks: songs(from, 10) },
            });
            break;
          }
          case "ampPlaylist":
            send({
              id: req.id,
              ok: true,
              result: { playlist: { id: req.params.id, name: "Fav", tracks: songs(1600, 5) } },
            });
            break;
          case "ampLibraryPlaylists":
            send({ id: req.id, ok: true, result: { playlists: [], more: false } });
            break;
          case "ampLibrarySongs":
            send({ id: req.id, ok: true, result: { tracks: songs(1600, 10), more: false } });
            break;
          case "ampStations":
            send({ id: req.id, ok: true, result: { personal: [], recent: [], stations: [] } });
            break;
          default:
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
  spawn: (program) => {
    if (!program.includes("amhelper")) throw new Error("no such program");
    return makeMockHelper();
  },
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
const advance = async (ms: number) => {
  mock.timers.tick(ms);
  await settle();
};

test("album and playlist pages attach origin and pass only id, kind and quality to amhelper play", async () => {
  await api.album({ id: "800" });
  await settle();
  assert.deepEqual(originOf("1200")?.ids, { "album-adam-id": "800" });

  rpcCalls.length = 0;
  await api.remotePlay({ ids: ids(1200, 10), start: 0, position: 0 });
  await settle();
  const playCall = rpcCalls.find((c) => c.method === "play")!;
  assert.equal(playCall.params.trackId, "1200");
  assert.equal(playCall.params.kind, "catalog");
  assert.equal(playCall.params.quality, "hires");
  const pre = rpcCalls.find((c) => c.method === "prefetch")!;
  assert.equal(pre.params.trackId, "1201");
});

test("background library fetches never emit legacy wake RPCs", async () => {
  await advance(2_000);
  rpcCalls.length = 0;
  await liked({ offset: 0 }, true);
  await libraryPlaylist("p.fav", true);
  await stations(undefined, true);
  await settle();
  assert.equal(rpcCalls.filter((c) => c.method === "wake").length, 0);
});
