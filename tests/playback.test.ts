// Remote playback hooks (`remotePlay`, `remotePause`, `remoteResume`,
// `remoteSeek`, `remoteVolume`, `remoteState`, `remoteDevices`, `remoteUse`)
// against a mock `amhelper --remote` JSONL process.

import assert from "node:assert/strict";
import { test } from "node:test";

const storage = new Map<string, unknown>([
  ["mediaUserToken", "user"],
  ["storefront", "us"],
]);
const settings: Record<string, string> = { audioQuality: "high" };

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
                nativeSupported: true,
              },
            });
            break;
          case "configure":
            send({ id: req.id, ok: true, result: { ok: true } });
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
                format: { codec: "aac", sampleRate: 48000, bitDepth: 24 },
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

const { remotePlay, remotePause, remoteResume, remoteSeek, remoteVolume, remoteState, remoteDevices, remoteUse } =
  await import("../src/remote.ts");

const flushAsync = async () => {
  for (let i = 0; i < 15; i++) await new Promise((r) => setImmediate(r));
};

test("remotePlay spawns bin/amhelper --remote, sends resolution to it, and prefetches ids[start+1]", async () => {
  rpcs.length = 0;
  settings.audioQuality = "high";

  await remotePlay({ ids: ["200", "101"], start: 0, position: 5000 });
  await flushAsync();

  assert.deepEqual(spawned, [{ cmd: "bin/amhelper", args: ["--remote"] }]);
  assert.ok(rpcs.some((r) => r.method === "hello"));
  assert.ok(rpcs.some((r) => r.method === "configure"));

  const playCall = rpcs.find((r) => r.method === "play")!;
  assert.equal(playCall.params.trackId, "200");
  assert.equal(playCall.params.kind, "catalog");
  assert.equal(playCall.params.quality, "high");
  assert.equal(playCall.params.position, 5000);

  const prefetchCall = rpcs.find((r) => r.method === "prefetch")!;
  assert.equal(prefetchCall.params.trackId, "101");
  assert.equal(prefetchCall.params.kind, "catalog");

  const st = await remoteState();
  assert.equal(st?.playing, true);
  assert.equal(st?.trackId, "200");
});

test("pause, resume, seek, volume, devices, useDevice, and natural ended push event", async () => {
  rpcs.length = 0;

  helperState.position = 30_400;
  await remotePause();
  await flushAsync();

  await remoteResume();
  await flushAsync();

  helperState.position = 45_200;
  await remoteSeek({ position: 90_800 });
  await flushAsync();

  await remoteVolume({ percent: 72 });
  assert.equal(helperState.volume, 72);

  const devs = await remoteDevices();
  assert.deepEqual(devs, [{ id: "default", name: "System Audio Output", active: true }]);
  await remoteUse({ deviceId: "default" });

  // Natural track EOF pushed asynchronously by amhelper -> remoteState() returns null; the helper reports it.
  pushEvent!({ event: "ended", trackId: "200", position: 9985, duration: 9985 });
  await flushAsync();
  assert.equal(await remoteState(), null);
});

test("lossless resolution is one helper play call, and upload tracks send kind=upload", async () => {
  rpcs.length = 0;
  settings.audioQuality = "hires";

  playResponder = (params) => ({
    ok: true,
    result: { trackId: params.trackId, position: 0, duration: 200_500 },
  });

  await remotePlay({ ids: ["100"], start: 0, position: 0 });
  const plays = rpcs.filter((r) => r.method === "play");
  assert.equal(plays.length, 1);
  assert.equal(plays[0].params.kind, "catalog");
  assert.equal(plays[0].params.quality, "hires");

  playResponder = null;
  rpcs.length = 0;
  await remotePlay({ ids: ["i.mine"], start: 0, position: 0 });
  const up = rpcs.find((r) => r.method === "play")!;
  assert.equal(up.params.kind, "upload");
});

test("continuous queues advance exactly once and ignore retired activations", async () => {
  rpcs.length = 0;
  settings.transitions = "3";
  settings.qualityPolicy = "strict";
  settings.equalizer = "vocal";
  playResponder = (params) => ({
    ok: true,
    result: { activation: 11, trackId: params.trackId, position: 0, duration: 30000 },
  });
  try {
    await remotePlay({ ids: ["100", "101", "102"], start: 0 });
    await flushAsync();
    const cfg = rpcs.find((r) => r.method === "configure")!.params;
    assert.equal(cfg.qualityPolicy.mode, "strict");
    assert.equal(cfg.equalizer.bands[0].frequency, 2400);
    const ahead = () => rpcs.filter((r) => r.method === "prefetch").map((r) => r.params);
    assert.deepEqual(ahead()[0].join, { after: 11, overlapMs: 3000 });
    const ev = {
      event: "transitioned",
      after: 11,
      activation: 12,
      trackId: "101",
      position: 3000,
      duration: 28000,
      overlapMs: 3000,
    };
    pushEvent!({ ...ev, after: 10 });
    await flushAsync();
    assert.equal(ahead().length, 1);
    pushEvent!(ev);
    pushEvent!(ev);
    await flushAsync();
    assert.equal(ahead().length, 2);
    assert.equal(ahead()[1].trackId, "102");
    assert.deepEqual(ahead()[1].join, { after: 12, overlapMs: 3000 });
    helperState = { ...helperState, trackId: "101", playing: true, ended: false };
    pushEvent!({ event: "ended", activation: 11, trackId: "101" });
    await flushAsync();
    assert.equal((await remoteState())?.trackId, "101");
    await remotePlay({ ids: ["100", "101", "101"], start: 0 });
    await flushAsync();
    assert.equal(ahead().at(-1)?.join, undefined);
    settings.transitions = "gapless";
    await remotePlay({ ids: ["100", "101"], start: 0 });
    await flushAsync();
    assert.deepEqual(ahead().at(-1)?.join, { after: 11, overlapMs: 0 });
    const { setSetting } = await import("../src/index.ts");
    const before = ahead().length;
    settings.transitions = "6";
    await setSetting({ key: "transitions", value: "6" });
    await flushAsync();
    assert.equal(ahead().length, before + 1);
    assert.deepEqual(ahead().at(-1)?.join, { after: 11, overlapMs: 6000 });
    settings.qualityPolicy = "stable";
    await setSetting({ key: "qualityPolicy", value: "stable" });
    await flushAsync();
    assert.equal(ahead().length, before + 2);
    assert.equal(rpcs.filter((r) => r.method === "configure").at(-1)?.params.qualityPolicy.mode, "stable");
    settings.equalizer = "bass";
    await setSetting({ key: "equalizer", value: "bass" });
    await flushAsync();
    assert.equal(ahead().length, before + 2);
    assert.equal(rpcs.filter((r) => r.method === "configure").at(-1)?.params.equalizer.bands[0].frequency, 85);
    settings.transitions = "";
    await remotePlay({ ids: ["100", "101"], start: 0 });
    await flushAsync();
    assert.equal(ahead().at(-1)?.join, undefined);
  } finally {
    playResponder = null;
    settings.transitions = "";
    settings.qualityPolicy = "";
    settings.equalizer = "";
  }
});

test("live radio starts at the live edge and never joins a song queue", async () => {
  rpcs.length = 0;
  await remotePlay({ ids: ["ra.978194965", "101"], start: 0, position: 12000 });
  await flushAsync();
  const play = rpcs.find((r) => r.method === "play")!;
  assert.equal(play.params.kind, "radio");
  assert.equal(play.params.position, 0);
  await remotePlay({ ids: ["101", "ra.978194965"], start: 0 });
  await flushAsync();
  assert.equal(
    rpcs.some((r) => r.method === "prefetch"),
    false,
  );
});

test("an interruption is a paused song and Play retries at the failure position", async () => {
  rpcs.length = 0;
  playResponder = (params) => ({
    ok: true,
    result: { activation: 31, trackId: params.trackId, position: params.position, duration: 40000 },
  });
  try {
    await remotePlay({ ids: ["100", "101"], start: 0 });
    helperState = {
      ...helperState,
      activation: 31,
      trackId: "100",
      failed: true,
      playing: false,
      ended: false,
      position: 1380,
      duration: 40000,
    };
    pushEvent!({
      event: "error",
      activation: 31,
      trackId: "100",
      position: 1380,
      message: "Playback was interrupted.",
    });
    pushEvent!({ event: "error", activation: 30, trackId: "100", position: 8999, message: "Stale error" });
    await flushAsync();
    const state = await remoteState();
    assert.equal(state?.trackId, "100");
    assert.equal(state?.playing, false);
    assert.equal(state?.position, 1380);
    await remoteResume();
    const retry = rpcs.filter((r) => r.method === "play").at(-1)!;
    assert.equal(retry.params.trackId, "100");
    assert.equal(retry.params.position, 1380);
    assert.equal(
      rpcs.some((r) => r.method === "resume"),
      false,
    );
  } finally {
    playResponder = null;
    helperState.failed = false;
  }
});

test("the host sees the playback cooldown without private helper fields", async () => {
  playResponder = () => ({
    ok: false,
    error: {
      code: "unavailable",
      message: "Temporarily unavailable",
      category: "rateLimited",
      status: 429,
      retryable: true,
      retryAfterMs: 60000,
      token: "private",
    },
  });
  try {
    await assert.rejects(remotePlay({ ids: ["123"], start: 0 }), (error: unknown) => {
      assert.ok(error instanceof Error);
      assert.equal("token" in error, false);
      assert.deepEqual(
        { ...error },
        { code: "unavailable", category: "rateLimited", status: 429, retryable: true, retryAfterMs: 60000 },
      );
      return true;
    });
  } finally {
    playResponder = null;
  }
});
