// Offline tests mock the helper. This opt-in run uses a real token file and
// a fresh helper, with volume and listening history off. Print counts and safe error categories only.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { setTimeout as delay } from "node:timers/promises";
import { load } from "./harness.ts";
import type { CodedError } from "../src/util.ts";
import type { Playlist, RemoteState, Station } from "../src/types/music.ts";

const file = process.env.APPLE_MUSIC_TOKEN_FILE;
if (!file) throw new Error("Set APPLE_MUSIC_TOKEN_FILE to a file holding a media-user-token");
const token = readFileSync(file, "utf8").trim();
if (!token) throw new Error("The token file is empty");
const { api, close } = await load({
  settings: {
    mediaUserToken: token,
    audioQuality: "high",
    listeningHistory: "off",
    matchSampleRate: "off",
    soundCheck: "off",
  },
});
const id = process.argv[2] || "1783644604";
const step = async (name: string, fn: () => Promise<number | void>) => {
  try {
    const count = await fn();
    console.log("ok", name, count ?? "");
  } catch (err) {
    // RPC errors can contain private paths or signed URLs.
    const { code, category, status, retryAfterMs } = (err ?? {}) as CodedError;
    const label = (value?: string) => (value && /^[A-Za-z_]{1,24}$/.test(value) ? value : "");
    console.error(
      "FAIL",
      name,
      label(code),
      label(category),
      Number.isInteger(status) ? status : "",
      Number.isInteger(retryAfterMs) ? retryAfterMs : "",
    );
    process.exitCode = 1;
  }
};
try {
  await step("account", async () => {
    assert.ok(await api.account());
  });
  await step("devices", async () => {
    const ds = await api.remoteDevices();
    assert.ok(ds.length);
    return ds.length;
  });
  await step("playback", async () => {
    await api.remoteVolume({ percent: 0 });
    await api.remotePlay({ ids: [id], start: 0 });
    const state = async (): Promise<RemoteState> => {
      const current = await api.remoteState();
      assert.equal(current?.trackId, id);
      assert.equal(current.volume, 0);
      return current;
    };
    const initial = await state();
    assert.ok(initial.playing);
    await api.remotePause();
    assert.equal((await state()).playing, false);
    await api.remoteResume();
    let latest = await state();
    const deadline = Date.now() + 20000;
    while ((latest.position < 1000 || latest.duration <= 0) && Date.now() < deadline) {
      await delay(100);
      latest = await state();
    }
    assert.ok(latest.position >= 1000 && latest.duration > 0);
    await api.remoteSeek({ position: Math.max(0, latest.duration - 3000) });
    const ending = Date.now() + 20000;
    while ((await api.remoteState()) && Date.now() < ending) await delay(200);
    assert.equal(await api.remoteState(), null);
    await api.remotePlay({ ids: [id], start: 0 });
    assert.ok((await state()).playing);
    await api.remotePause();
    return latest.duration;
  });
  await step("lyrics", async () => (await api.lyrics({ id }))?.lines.length ?? 0);
  await step("recent", async () => (await api.recent()).length);
  await step("liked", async () => (await api.liked({ offset: 0 })).tracks.length);
  await step("isLiked", async () => {
    await api.isLiked({ ids: [id] });
  });
  await step("saved albums", async () => (await api.savedAlbums({ offset: 0 })).albums.length);
  await step("playlists", async () => {
    const lists: Playlist[] = await api.playlists();
    if (lists.length) assert.ok(Array.isArray((await api.playlist({ id: lists[0].id })).tracks));
    return lists.length;
  });
  await step("stations", async () => {
    const stations: Station[] = await api.stations();
    if (stations.length) assert.ok(Array.isArray(await api.stationNext({ id: stations[0].id })));
    return stations.length;
  });
  await step("home", async () => (await api.home()).sections.length);
  await step("recently added", async () => (await api.browse({ page: "recentlyAdded" })).sections.length);
} finally {
  await close();
}
