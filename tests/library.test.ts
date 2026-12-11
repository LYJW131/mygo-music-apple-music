// The listener's own playlists opened by catalog ID vs unsaving editable playlists
// through the amhelper AMP RPC contract.

import assert from "node:assert/strict";
import { test } from "node:test";

const storage = new Map<string, unknown>([
  ["mediaUserToken", "token"],
  ["storefront", "us"],
]);
const library: Record<string, { canEdit: boolean; catalog: string }> = {
  "p.mine": { canEdit: true, catalog: "pl.u-mine" },
  "p.theirs": { canEdit: false, catalog: "pl.u-theirs" },
  "p.down": { canEdit: false, catalog: "pl.u-down" },
};
const deleted: string[] = [];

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
          case "ampPlaylist": {
            const id = String(req.params?.id ?? "");
            if (id === "pl.u-mine" || id === "p.mine") {
              send({
                id: req.id,
                ok: true,
                result: {
                  playlist: { id: "p.mine", name: "p.mine", mine: true, saved: false, canEdit: true, tracks: [] },
                },
              });
            } else if (id === "pl.u-theirs" || id === "pl.u-down") {
              send({
                id: req.id,
                ok: true,
                result: { playlist: { id, name: id, mine: false, saved: true, canEdit: false, tracks: [] } },
              });
            } else {
              send({ id: req.id, ok: false, error: { code: "unavailable", message: "Apple Music doesn't have this" } });
            }
            break;
          }
          case "ampRemoveLibraryPlaylist": {
            const id = String(req.params?.id ?? "");
            const libId = id.startsWith("p.")
              ? id
              : (Object.entries(library).find(([, p]) => p.catalog === id)?.[0] ?? "");
            if (libId && library[libId]?.canEdit) {
              send({
                id: req.id,
                ok: false,
                error: { code: "unsupported", message: "cannot remove editable playlist" },
              });
            } else {
              if (libId) deleted.push(libId);
              send({ id: req.id, ok: true, result: { ok: true } });
            }
            break;
          }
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

const { playlist } = await import("../src/pages.ts");
const { savePlaylist } = await import("../src/library.ts");

test("their own playlist by its catalog ID opens as theirs, not as one they saved", async () => {
  const own = await playlist({ id: "pl.u-mine" });
  assert.equal(own.id, "p.mine");
  assert.equal(own.mine, true);
  assert.equal(own.saved, false);

  const saved = await playlist({ id: "pl.u-theirs" });
  assert.equal(saved.id, "pl.u-theirs");
  assert.equal(saved.mine, false);
  assert.equal(saved.saved, true);

  // Without an answer from the library, the playlist still opens, from the catalog.
  const down = await playlist({ id: "pl.u-down" });
  assert.equal(down.id, "pl.u-down");
  assert.equal(down.saved, true);
});

test("unsaving never deletes a playlist they made", async () => {
  for (const id of ["pl.u-mine", "p.mine"]) {
    await assert.rejects(
      () => savePlaylist({ id, on: false }),
      (e: { code?: string }) => e.code === "unsupported",
    );
  }
  assert.deepEqual(deleted, []);
  await savePlaylist({ id: "pl.u-theirs", on: false });
  assert.deepEqual(deleted, ["p.theirs"]);
});
