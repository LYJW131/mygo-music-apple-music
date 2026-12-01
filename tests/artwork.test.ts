// Personal playlist / library covers hosted on blobstore.apple.com are fetched
// through amhelper before playlists() / libraryPlaylist() return so the first
// render already carries file:// URLs instead of undefined.

import assert from "node:assert/strict";
import { test } from "node:test";

const storage = new Map<string, unknown>();
const coverCalls: { name: string; url: string }[] = [];
let coverDelayMs = 0;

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
        const req = JSON.parse(raw) as { id: number; method: string; params?: Record<string, string> };
        if (req.method === "hello") {
          send({
            id: req.id,
            ok: true,
            result: {
              version: "2",
              platform: "darwin",
              arch: "arm64",
              localWrapperSupported: true,
              httpPort: 12345,
              httpSecret: "sec",
            },
          });
        } else if (req.method === "cover") {
          const name = req.params?.name ?? "";
          const url = req.params?.url ?? "";
          coverCalls.push({ name, url });
          const reply = () => send({ id: req.id, ok: true, result: { url: `http://127.0.0.1:12345/cover/${name}` } });
          if (coverDelayMs > 0) setTimeout(reply, coverDelayMs);
          else reply();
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
  platform: "darwin",
  arch: "arm64",
  dir: "/plugin",
  dataDir: "/tmp/MyGo Music/apple-music",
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

const { ensureCovers, keptArt } = await import("../src/artwork.ts");

const BLOB_A = "https://store-030.blobstore.apple.com/sq/51/94/cc/5194ccf7-8d6a-655b-b9e2-00ef5180ed89/image?X-Amz=1";
const BLOB_B = "https://store-031.blobstore.apple.com/sq/aa/bb/cc/aaaaaaaa-1111-2222-3333-444444444444/image?X-Amz=2";

test("ensureCovers fetches uncached blobstore covers before keptArt returns and deduplicates concurrent asks", async () => {
  storage.clear();
  coverCalls.length = 0;
  coverDelayMs = 10;

  await Promise.all([ensureCovers([{ url: BLOB_A }, { url: BLOB_B }]), ensureCovers([{ url: BLOB_A }])]);

  assert.equal(coverCalls.length, 2);
  assert.equal(
    keptArt({ url: BLOB_A }),
    "file:///tmp/MyGo%20Music/apple-music/cover-5194ccf7-8d6a-655b-b9e2-00ef5180ed89.jpg",
  );
  assert.equal(
    keptArt({ url: BLOB_B }),
    "file:///tmp/MyGo%20Music/apple-music/cover-aaaaaaaa-1111-2222-3333-444444444444.jpg",
  );

  // Warm cache: no additional RPCs.
  await ensureCovers([{ url: BLOB_A }, { url: BLOB_B }]);
  assert.equal(coverCalls.length, 2);
});

test("ensureCovers respects its timeout when a cover fetch is slow", async () => {
  storage.clear();
  coverCalls.length = 0;
  coverDelayMs = 500;

  const start = Date.now();
  await ensureCovers([{ url: BLOB_A }], 40);
  const elapsed = Date.now() - start;
  assert.ok(elapsed < 300, `expected timeout around 40ms, took ${elapsed}ms`);
});
