// Personal playlist / library covers hosted on blobstore.apple.com are
// registered with amhelper's on-demand loopback proxy before playlists() /
// libraryPlaylist() return so every cover immediately gets a working URL.

import assert from "node:assert/strict";
import { test } from "node:test";

const storage = new Map<string, unknown>();
const registerCalls: { name: string; url: string }[][] = [];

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
        } else if (req.method === "coverRegister") {
          registerCalls.push(req.params?.items ?? []);
          send({ id: req.id, ok: true, result: { baseUrl: "http://127.0.0.1:12345/sec/cover/" } });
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

test("ensureCovers registers uncached blobstore covers in one RPC and keptArt returns loopback URLs immediately", async () => {
  storage.clear();
  registerCalls.length = 0;

  await ensureCovers([{ url: BLOB_A }, { url: BLOB_B }, { url: BLOB_A }]);

  assert.equal(registerCalls.length, 1);
  assert.deepEqual(
    registerCalls[0].map((i) => i.name),
    ["cover-5194ccf7-8d6a-655b-b9e2-00ef5180ed89.jpg", "cover-aaaaaaaa-1111-2222-3333-444444444444.jpg"],
  );
  assert.equal(
    keptArt({ url: BLOB_A }),
    "http://127.0.0.1:12345/sec/cover/cover-5194ccf7-8d6a-655b-b9e2-00ef5180ed89.jpg",
  );
  assert.equal(
    keptArt({ url: BLOB_B }),
    "http://127.0.0.1:12345/sec/cover/cover-aaaaaaaa-1111-2222-3333-444444444444.jpg",
  );

  // Already registered: no duplicate RPCs.
  await ensureCovers([{ url: BLOB_A }, { url: BLOB_B }]);
  assert.equal(registerCalls.length, 1);

  // Already cached in storage: returns file:// URL directly.
  storage.set("covers", { "5194ccf7-8d6a-655b-b9e2-00ef5180ed89": Date.now() });
  assert.equal(
    keptArt({ url: BLOB_A }),
    "file:///tmp/MyGo%20Music/apple-music/cover-5194ccf7-8d6a-655b-b9e2-00ef5180ed89.jpg",
  );
});
