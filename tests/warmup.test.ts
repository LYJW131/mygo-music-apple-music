// What's fetched ahead of the library, asked for by the app while it waits
// for the app: offline, against a mock amhelper answering each list with pages
// so that paged fetches pause between pages.
import assert from "node:assert/strict";
import { test } from "node:test";

const storage = new Map<string, unknown>([
  ["mediaUserToken", "token"],
  ["storefront", "us"],
]);
let asked = 0;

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
        const offset = Number(req.params?.offset ?? 0);
        if (req.method.startsWith("amp")) asked++;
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
                playlists: [{ id: `p.${offset}`, name: `pl ${offset}`, canEdit: false, canDelete: false }],
                total: 101,
                more: offset === 0,
              },
            });
            break;
          case "ampLibrarySongs":
            send({
              id: req.id,
              ok: true,
              result: {
                tracks: [
                  {
                    id: String(1000 + offset),
                    name: `song ${offset}`,
                    artistName: "A",
                    albumName: "B",
                    duration: 1000,
                  },
                ],
                total: 101,
                more: offset === 0,
              },
            });
            break;
          case "ampLibraryAlbums":
            send({
              id: req.id,
              ok: true,
              result: {
                albums: [{ id: String(2000 + offset), name: `album ${offset}`, artistName: "A" }],
                total: 101,
                more: offset === 0,
              },
            });
            break;
          case "ampStations":
            send({
              id: req.id,
              ok: true,
              result: {
                personal: [{ id: "ra.1", name: "Your Station" }],
                recent: [],
                stations: [{ id: "ra.1", name: "Your Station" }],
              },
            });
            break;
          case "ampRecentlyAdded":
            send({
              id: req.id,
              ok: true,
              result: {
                albums: [{ id: String(3000 + offset), name: `recent ${offset}`, artistName: "A" }],
                playlists: [],
                total: 101,
                more: offset === 0,
              },
            });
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

const { foreground, forgetAll } = await import("../src/background.ts");
const { AHEAD } = await import("../src/warmup.ts");

const settled = (p: Promise<unknown>) =>
  Promise.race([
    p.then(
      () => "answered",
      () => "answered",
    ),
    new Promise<string>((r) => setTimeout(() => r("stuck"), 4000)),
  ]);

test("each thing fetched ahead answers the app that asks for it while it waits for the app", async () => {
  assert.ok(AHEAD.length >= 5, "the warm-up's steps aren't the ones this walks");
  for (const [i, step] of AHEAD.entries()) {
    forgetAll();
    let release!: () => void;
    const busy = foreground(() => new Promise<void>((r) => (release = r)))();
    const before = asked;
    const ahead = step(true);
    ahead.catch(() => {});
    await new Promise((r) => setTimeout(r, 50));
    assert.ok(asked > before, `step ${i} asked amhelper for nothing`);
    const own = foreground(() => step(false))();
    own.catch(() => {});
    assert.equal(await settled(own), "answered", `step ${i}: the app's ask for it never ended`);
    release();
    await busy;
    assert.equal(await settled(ahead), "answered", `step ${i}: what was fetched ahead never ended`);
  }
});
