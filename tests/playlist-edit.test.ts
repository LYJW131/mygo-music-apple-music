// Editing the listener's own playlists through amhelper AMP RPCs while Apple
// lags behind on eventual consistency: optimistic read-back reflects edits at once.

import assert from "node:assert/strict";
import { test } from "node:test";

const storage = new Map<string, unknown>([
  ["mediaUserToken", "token"],
  ["storefront", "us"],
]);

const makeTrack = (id: string, libraryId: string, uploaded = false) => ({
  id,
  libraryId,
  name: id,
  artistName: "Artist",
  albumName: "Album",
  duration: 180_000,
  uploaded,
});

const original = [makeTrack("100", "i.a"), makeTrack("200", "i.b"), makeTrack("i.up", "i.up", true)];
let answered = { name: "Mine", tracks: original, gone: false };
const asked: { method: string; params: Record<string, any> }[] = [];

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
        const req = JSON.parse(raw) as { id: number; method: string; params?: Record<string, any> };
        const params = req.params ?? {};
        switch (req.method) {
          case "hello":
            send({
              id: req.id,
              ok: true,
              result: { version: "2", platform: "linux", arch: "amd64", nativeSupported: true },
            });
            break;
          case "configure":
            send({ id: req.id, ok: true, result: { ok: true } });
            break;
          case "ampLibraryPlaylists":
            send({
              id: req.id,
              ok: true,
              result: {
                playlists: answered.gone
                  ? []
                  : [
                      {
                        id: "p.mine",
                        name: answered.name,
                        mine: true,
                        saved: false,
                        canEdit: true,
                        lastModifiedDate: "2026-01-01",
                      },
                    ],
                more: false,
              },
            });
            break;
          case "ampPlaylist":
            send({
              id: req.id,
              ok: true,
              result: {
                playlist: {
                  id: "p.mine",
                  name: answered.name,
                  mine: true,
                  saved: false,
                  canEdit: true,
                  tracks: answered.tracks,
                },
              },
            });
            break;
          case "ampReorderPlaylist": {
            const from = Number(params.from);
            const to = Number(params.to);
            if (from < 0 || to < 0 || from >= answered.tracks.length || to >= answered.tracks.length) {
              send({
                id: req.id,
                ok: false,
                error: { code: "unsupported", message: "The playlist changed elsewhere. Try again in a moment." },
              });
              break;
            }
            asked.push({ method: req.method, params });
            send({ id: req.id, ok: true, result: { ok: true } });
            break;
          }
          case "ampRemoveFromPlaylist": {
            const ids = (params.trackIds as string[]) ?? [];
            const found = ids.some((id) => answered.tracks.some((tr) => tr.id === id || tr.libraryId === id));
            if (!found) {
              send({
                id: req.id,
                ok: false,
                error: { code: "unsupported", message: "The playlist changed elsewhere. Try again in a moment." },
              });
              break;
            }
            asked.push({ method: req.method, params });
            send({ id: req.id, ok: true, result: { ok: true } });
            break;
          }
          case "ampRenamePlaylist":
          case "ampAddToPlaylist":
          case "ampDeletePlaylist":
            asked.push({ method: req.method, params });
            send({ id: req.id, ok: true, result: { ok: true } });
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
  spawn: () => makeMockHelper(),
};

const lib = await import("../src/library.ts");
const { playlist } = await import("../src/pages.ts");
const take = () => asked.splice(0);
const ids = async () => (await playlist({ id: "p.mine" })).tracks!.map((x) => x.id);

test("moving a song delegates to ampReorderPlaylist and reads back the new order at once", async () => {
  assert.deepEqual(await ids(), ["100", "200", "i.up"]);
  await lib.movePlaylistTrack({ id: "p.mine", from: 2, to: 0 });
  assert.deepEqual(take(), [{ method: "ampReorderPlaylist", params: { id: "p.mine", from: 2, to: 0 } }]);
  // Apple still answers with the old order: the new one is what shows.
  assert.deepEqual(await ids(), ["i.up", "100", "200"]);
  // A move out of range surfaces unsupported and changes nothing.
  await assert.rejects(
    () => lib.movePlaylistTrack({ id: "p.mine", from: 5, to: 0 }),
    (e: { code?: string }) => e.code === "unsupported",
  );
  assert.equal(take().length, 0);
});

test("taking a song out delegates to ampRemoveFromPlaylist and updates the optimistic list", async () => {
  await lib.removeFromPlaylist({ id: "p.mine", trackIds: ["100"] });
  assert.deepEqual(take(), [{ method: "ampRemoveFromPlaylist", params: { id: "p.mine", trackIds: ["100"] } }]);
  assert.deepEqual(await ids(), ["i.up", "200"]);
  // A song that isn't there surfaces unsupported.
  await assert.rejects(
    () => lib.removeFromPlaylist({ id: "p.mine", trackIds: ["999"] }),
    (e: { code?: string }) => e.code === "unsupported",
  );
});

test("a new name shows at once, in the playlist and the list of them", async () => {
  await lib.renamePlaylist({ id: "p.mine", name: "Renamed" });
  assert.deepEqual(take(), [{ method: "ampRenamePlaylist", params: { id: "p.mine", name: "Renamed" } }]);
  assert.equal((await playlist({ id: "p.mine" })).name, "Renamed");
  assert.deepEqual(
    (await lib.playlists()).map((p) => p.name),
    ["Renamed"],
  );
});

test("songs added after an edit are Apple's to say", async () => {
  answered = { ...answered, tracks: [...original, makeTrack("300", "i.c")] };
  await lib.addToPlaylist({ id: "p.mine", trackIds: ["300"] });
  assert.deepEqual(take(), [{ method: "ampAddToPlaylist", params: { id: "p.mine", trackIds: ["300"] } }]);
  assert.deepEqual(await ids(), ["100", "200", "i.up", "300"]);
});

test("a deleted playlist is gone at once, though Apple still lists it", async () => {
  await lib.deletePlaylist({ id: "p.mine" });
  assert.deepEqual(take(), [{ method: "ampDeletePlaylist", params: { id: "p.mine" } }]);
  assert.deepEqual(await lib.playlists(), []);
  await assert.rejects(
    () => playlist({ id: "p.mine" }),
    (e: { code?: string }) => e.code === "unavailable",
  );
});
