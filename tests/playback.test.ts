// Remote playback hooks (`remotePlay`, `remotePause`, `remoteResume`,
// `remoteSeek`, `remoteVolume`, `remoteState`, `remoteDevices`, `remoteUse`)
// against a mock `amhelper --remote` JSONL process and mock Apple endpoints.

import assert from "node:assert/strict";
import { mock, test } from "node:test";

const storage = new Map<string, unknown>();
const settings: Record<string, string> = { audioQuality: "high" };
const jwt = `e30.${Buffer.from(JSON.stringify({ exp: 4e9 })).toString("base64url")}.sig`;
storage.set("devToken", jwt);
storage.set("mediaUserToken", "user");
storage.set("storefront", "us");

interface RecordedRpc {
  method: string;
  params: Record<string, any>;
}

const rpcs: RecordedRpc[] = [];
const spawned: { cmd: string; args: string[] }[] = [];
let pushEvent: ((ev: unknown) => void) | null = null;
let playResponder:
  | ((
      params: Record<string, any>,
    ) => { ok: true; result: unknown } | { ok: false; error: { code?: string; message: string } })
  | null = null;
let helperState: Record<string, any> = {
  playing: false,
  trackId: "",
  position: 0,
  duration: 0,
  volume: 100,
  device: "default",
  ended: false,
};

function createMockProcess(): HostProcess {
  const queue: string[] = [];
  const waiters: ((line: string | null) => void)[] = [];
  const send = (obj: unknown) => {
    const line = JSON.stringify(obj);
    const w = waiters.shift();
    if (w) w(line);
    else queue.push(line);
  };
  pushEvent = send;

  return {
    pid: 42,
    write: (text) => {
      for (const raw of text.split("\n")) {
        if (!raw.trim()) continue;
        const req = JSON.parse(raw) as { id: number; method: string; params: Record<string, any> };
        rpcs.push({ method: req.method, params: req.params });
        switch (req.method) {
          case "hello":
            send({
              id: req.id,
              ok: true,
              result: {
                version: "2",
                platform: "darwin",
                arch: "arm64",
                localWrapperSupported: true,
                httpPort: 50001,
                httpSecret: "sec",
              },
            });
            break;
          case "configure":
            send({ id: req.id, ok: true, result: { ok: true } });
            break;
          case "widevineChallenge":
            send({ id: req.id, ok: true, result: { sessionId: "wv-1", challenge: "Y2hhbGxlbmdl" } });
            break;
          case "widevineKeys":
            send({ id: req.id, ok: true, result: { keyHex: "aa".repeat(16) } });
            break;
          case "play": {
            if (playResponder) {
              const r = playResponder(req.params);
              send({ id: req.id, ...r });
              break;
            }
            const prevTrackId = helperState.trackId || undefined;
            const prevPosition = helperState.position || 0;
            const wasPlaying = !!helperState.playing;
            helperState = {
              playing: true,
              trackId: req.params.trackId,
              position: req.params.position ?? 0,
              duration: req.params.duration ?? 200_000,
              volume: helperState.volume,
              device: "default",
              ended: false,
            };
            send({
              id: req.id,
              ok: true,
              result: {
                trackId: req.params.trackId,
                position: helperState.position,
                duration: helperState.duration,
                prevTrackId,
                prevPosition,
                wasPlaying,
                format: { codec: req.params.kind === "alac" ? "alac" : "aac", sampleRate: 48000, bitDepth: 24 },
              },
            });
            break;
          }
          case "prefetch":
            send({ id: req.id, ok: true, result: { ok: true } });
            break;
          case "pause": {
            const wasPlaying = !!helperState.playing;
            helperState.playing = false;
            send({
              id: req.id,
              ok: true,
              result: {
                trackId: helperState.trackId,
                position: helperState.position,
                duration: helperState.duration,
                wasPlaying,
              },
            });
            break;
          }
          case "resume":
            helperState.playing = true;
            send({
              id: req.id,
              ok: true,
              result: { trackId: helperState.trackId, position: helperState.position, duration: helperState.duration },
            });
            break;
          case "seek": {
            const from = helperState.position;
            helperState.position = req.params.position;
            send({
              id: req.id,
              ok: true,
              result: {
                trackId: helperState.trackId,
                from,
                position: helperState.position,
                duration: helperState.duration,
                playing: helperState.playing,
              },
            });
            break;
          }
          case "volume":
            helperState.volume = req.params.percent;
            send({ id: req.id, ok: true, result: { volume: helperState.volume } });
            break;
          case "state":
            send({ id: req.id, ok: true, result: { ...helperState } });
            break;
          case "devices":
            send({
              id: req.id,
              ok: true,
              result: { devices: [{ id: "default", name: "System Audio Output", active: true }] },
            });
            break;
          case "useDevice":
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
  platform: "darwin",
  arch: "arm64",
  dir: "/plugin",
  dataDir: "/data",
  storage: {
    get: <T>(k: string) => (storage.has(k) ? (structuredClone(storage.get(k)) as T) : undefined),
    set: (k, v) => void storage.set(k, structuredClone(v)),
    remove: (k) => void storage.delete(k),
  },
  setting: (k) => settings[k] ?? "",
  t: (text) => text,
  language: () => "en",
  removeDataDir: () => {},
  openURL: () => {},
  spawn: (cmd, args) => {
    spawned.push({ cmd, args });
    return createMockProcess();
  },
};

const MEDIA = "https://aod-ssl.itunes.apple.com/itunes-assets/a/mzaf_1.rmhq.aac.wa.mp4";
const PLAYLIST = "https://aod-ssl.itunes.apple.com/itunes-assets/a/mzaf_1.rphq.aac.wa.m3u8";
const KEY_URI = `data:text/plain;base64,${Buffer.alloc(16, 7).toString("base64")}`;
const playlist = [
  "#EXTM3U",
  `#EXT-X-KEY:METHOD=SAMPLE-AES-CTR,KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed",URI="${KEY_URI}"`,
  `#EXT-X-MAP:URI="mzaf_1.rmhq.aac.wa.mp4",BYTERANGE="1006@0"`,
  "#EXTINF:9.98458,",
  "#EXT-X-BYTERANGE:342504@1006",
  "mzaf_1.rmhq.aac.wa.mp4",
].join("\n");
const UPLOAD = "https://store-033.blobstore.apple.com/x/song.m4a?sig=2";
const activitySent: Record<string, any>[] = [];

mock.method(globalThis, "fetch", async (input: string | URL, init?: RequestInit) => {
  const url = String(input);
  if (url === "https://universal-activity-service.itunes.apple.com/play") {
    const parsed = JSON.parse(String(init?.body)) as { data: Record<string, any>[] };
    activitySent.push(...parsed.data);
    return Response.json({});
  }
  if (url.includes("/v1/catalog/us/songs/")) {
    const id = url.match(/\/songs\/(\d+)/)![1];
    return Response.json({
      data: [
        {
          id,
          type: "songs",
          attributes: {
            durationInMillis: 210_000,
            audioTraits: ["lossless", "hi-res-lossless"],
            extendedAssetUrls: { enhancedHls: `https://aod.itunes.apple.com/${id}.m3u8` },
          },
        },
      ],
    });
  }
  if (url.includes("webPlayback") && (JSON.parse(String(init?.body)) as { isLibrary?: boolean }).isLibrary) {
    return Response.json({
      songList: [{ assets: [{ URL: UPLOAD, metadata: { fileExtension: "m4a" } }] }],
    });
  }
  if (url.includes("webPlayback")) {
    return Response.json({ songList: [{ assets: [{ flavor: "28:ctrp256", URL: PLAYLIST }] }] });
  }
  if (url === PLAYLIST) return new Response(playlist);
  if (url.includes("acquireWebPlaybackLicense")) {
    return Response.json({ license: "bGljZW5zZQ==" });
  }
  throw new Error(`unexpected fetch ${url}`);
});

storage.set("resolved", {
  "100": { m: MEDIA, k: "00".repeat(16), s: 200.5 },
  "101": { m: MEDIA, k: "11".repeat(16), s: 180 },
});

const { remotePlay, remotePause, remoteResume, remoteSeek, remoteVolume, remoteState, remoteDevices, remoteUse } =
  await import("../src/remote.ts");

const flushAsync = async () => {
  for (let i = 0; i < 15; i++) await new Promise((r) => setImmediate(r));
};

test("remotePlay spawns bin/amhelper --remote, resolves Widevine via RPC, plays, and prefetches ids[start+1]", async () => {
  rpcs.length = 0;
  activitySent.length = 0;
  settings.audioQuality = "high";

  await remotePlay({ ids: ["200", "101"], start: 0, position: 5000 });
  await flushAsync();

  assert.deepEqual(spawned, [{ cmd: "bin/amhelper", args: ["--remote"] }]);
  assert.ok(rpcs.some((r) => r.method === "hello"));
  assert.ok(rpcs.some((r) => r.method === "configure"));
  assert.ok(rpcs.some((r) => r.method === "widevineChallenge"));
  assert.ok(rpcs.some((r) => r.method === "widevineKeys"));

  const playCall = rpcs.find((r) => r.method === "play")!;
  assert.equal(playCall.params.trackId, "200");
  assert.equal(playCall.params.kind, "aac");
  assert.equal(playCall.params.aacKeyHex, "aa".repeat(16));
  assert.equal(playCall.params.position, 5000);

  const prefetchCall = rpcs.find((r) => r.method === "prefetch")!;
  assert.equal(prefetchCall.params.trackId, "101");
  assert.equal(prefetchCall.params.kind, "aac");

  const st = await remoteState();
  assert.equal(st?.playing, true);
  assert.equal(st?.trackId, "200");
});

test("pause, resume, seek, volume, devices, useDevice, and natural ended push event", async () => {
  rpcs.length = 0;
  activitySent.length = 0;

  helperState.position = 30_400;
  await remotePause();
  await flushAsync();
  assert.equal(activitySent.at(-1)?.["end-reason-type"], 3);

  await remoteResume();
  await flushAsync();
  assert.equal(activitySent.at(-1)?.["event-type"], 1);

  helperState.position = 45_200;
  await remoteSeek({ position: 90_800 });
  await flushAsync();
  assert.equal(activitySent.at(-2)?.["end-reason-type"], 12);
  assert.equal(activitySent.at(-1)?.["end-reason-type"], 13);

  await remoteVolume({ percent: 72 });
  assert.equal(helperState.volume, 72);

  const devs = await remoteDevices();
  assert.deepEqual(devs, [{ id: "default", name: "System Audio Output", active: true }]);
  await remoteUse({ deviceId: "default" });

  // Natural track EOF pushed asynchronously by amhelper -> remoteState() returns null & reports END_NATURAL_END (7).
  pushEvent!({ event: "ended", trackId: "200", position: 9985, duration: 9985 });
  await flushAsync();
  assert.equal(await remoteState(), null);
  assert.equal(activitySent.at(-1)?.["end-reason-type"], 7);
});

test("lossless FairPlay play falls back cleanly to AAC if wrapper fails, and upload tracks send kind=upload", async () => {
  rpcs.length = 0;
  settings.audioQuality = "hires";

  let firstAttempt = true;
  playResponder = (params) => {
    if (firstAttempt && params.kind === "alac") {
      firstAttempt = false;
      return { ok: false, error: { code: "internal", message: "wrapper offline" } };
    }
    return {
      ok: true,
      result: { trackId: params.trackId, position: 0, duration: 200_500 },
    };
  };

  await remotePlay({ ids: ["100"], start: 0, position: 0 });
  const plays = rpcs.filter((r) => r.method === "play");
  assert.equal(plays.length, 2);
  assert.equal(plays[0].params.kind, "alac");
  assert.equal(plays[0].params.codec, "alac");
  assert.equal(plays[0].params.maxRate, 192000);
  assert.equal(plays[1].params.kind, "aac");

  playResponder = null;
  rpcs.length = 0;
  await remotePlay({ ids: ["i.mine"], start: 0, position: 0 });
  const up = rpcs.find((r) => r.method === "play")!;
  assert.equal(up.params.kind, "upload");
  assert.equal(up.params.uploadUrl, UPLOAD);
});
