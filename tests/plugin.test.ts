// The built plugin, loaded as MyGo Music loads it, without asking Apple
// anything: what it exports, its manifest/locales, and what it says signed out.

import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { dist, load } from "./harness.ts";

test("exports what the app calls for playback: remote, and nothing else", async () => {
  const { api } = await load();
  assert.deepEqual(Object.keys(api).sort(), [
    "account",
    "addToPlaylist",
    "album",
    "artist",
    "browse",
    "createPlaylist",
    "deletePlaylist",
    "home",
    "isLiked",
    "like",
    "liked",
    "lyrics",
    "movePlaylistTrack",
    "playlist",
    "playlists",
    "recent",
    "remoteDevices",
    "remotePause",
    "remotePlay",
    "remoteResume",
    "remoteSeek",
    "remoteState",
    "remoteUse",
    "remoteVolume",
    "removeFromPlaylist",
    "renamePlaylist",
    "saveAlbum",
    "savePlaylist",
    "savedAlbums",
    "search",
    "setSetting",
    "signIn",
    "signOut",
    "stationNext",
    "stations",
    "suggest",
  ]);
});

test("signed out, the library and playback ask to sign in before asking Apple", async () => {
  const { api } = await load();
  assert.equal(await api.account(), null);
  for (const call of [
    () => api.playlists(),
    () => api.liked({ offset: 0 }),
    () => api.savedAlbums({ offset: 0 }),
    () => api.browse({ page: "recentlyAdded" }),
    () => api.remotePlay({ ids: ["1783644604"], start: 0, position: 0 }),
  ]) {
    await assert.rejects(call, (e: { code?: string }) => e.code === "signIn");
  }
  assert.equal((await api.stations()).length, 0);
  assert.equal(await api.lyrics({ id: "1783644604" }), null);
  // Uploaded songs require sign-in; non-track IDs fail as unavailable.
  await assert.rejects(
    () => api.remotePlay({ ids: ["i.abc"], start: 0, position: 0 }),
    (e: { code?: string }) => e.code === "signIn",
  );
  await assert.rejects(
    () => api.remotePlay({ ids: ["ra.abc"], start: 0, position: 0 }),
    (e: { code?: string }) => e.code === "unavailable",
  );
});

test("a media-user-token given in the settings signs in, and out once it's emptied", async () => {
  const settings: Record<string, string> = {};
  const { api, storage } = await load({ settings, language: "en" });
  settings.mediaUserToken = "Cookie: geo=US; media-user-token=AbC+/12=; itspod=55";
  await api.setSetting({ key: "mediaUserToken", value: settings.mediaUserToken });
  assert.equal(storage.get("mediaUserToken"), "AbC+/12=");

  await api.signOut();
  assert.equal(await api.account(), null);

  settings.mediaUserToken = "cookie:media-user-token=Spaceless";
  await api.setSetting({ key: "mediaUserToken", value: settings.mediaUserToken });
  assert.equal(storage.get("mediaUserToken"), "Spaceless");

  settings.mediaUserToken = ' "XyZ" ';
  await api.setSetting({ key: "mediaUserToken", value: settings.mediaUserToken });
  assert.equal(storage.get("mediaUserToken"), "XyZ");

  settings.mediaUserToken = "geo=US; itspod=55";
  await assert.rejects(
    () => api.setSetting({ key: "mediaUserToken", value: settings.mediaUserToken }),
    (e: { code?: string }) => e.code === "setup",
  );
  assert.equal(storage.get("mediaUserToken"), "XyZ");

  settings.mediaUserToken = "";
  await api.setSetting({ key: "mediaUserToken", value: "" });
  assert.equal(storage.get("mediaUserToken"), undefined);
  assert.equal(await api.account(), null);
});

test("a token signed in with another way stays when the setting is emptied", async () => {
  const settings: Record<string, string> = { mediaUserToken: "Old" };
  const storage = new Map<string, unknown>([
    ["givenToken", "Old"],
    ["mediaUserToken", "FromTheWindow"],
  ]);
  const { api } = await load({ settings, storage });
  settings.mediaUserToken = "";
  await api.setSetting({ key: "mediaUserToken", value: "" });
  assert.equal(storage.get("mediaUserToken"), "FromTheWindow");
  assert.equal(storage.has("givenToken"), false);
});

test("upgrading from 0.3.x with a Wrapper Address keeps the remote wrapper and its sign-in", async () => {
  const settings: Record<string, string> = { wrapper: "http://127.0.0.1:9", wrapperAccount: "" };
  const storage = new Map<string, unknown>([
    ["wrapperAccount", { of: "http://127.0.0.1:9\n", token: "FromWrapper", next: 4e12 }],
    ["mediaUserToken", "FromWrapper"],
  ]);
  const { api } = await load({ settings, storage, withoutHelper: true });
  await api.setSetting({ key: "wrapperAccount", value: "" });
  assert.equal(storage.get("legacyRemote"), true);
  const remembered = storage.get("wrapperAccount") as Record<string, { of: string }>;
  assert.equal(remembered["remote\nhttp://127.0.0.1:9\n"]?.of, "remote\nhttp://127.0.0.1:9\n");
  assert.equal(storage.get("mediaUserToken"), "FromWrapper");

  // Choosing a Sign-in Source ends the fallback: web sign-in drops the wrapper's account.
  settings.source = "";
  await api.setSetting({ key: "source", value: "" });
  assert.equal(storage.has("legacyRemote"), false);
  assert.equal(storage.get("mediaUserToken"), undefined);
});

test("a new listener without a Wrapper Address starts on web sign-in", async () => {
  const settings: Record<string, string> = {};
  const storage = new Map<string, unknown>();
  const { api } = await load({ settings, storage, withoutHelper: true });
  await api.setSetting({ key: "wrapperAccount", value: "" });
  assert.equal(storage.get("sourceChecked"), true);
  assert.equal(storage.has("legacyRemote"), false);
});

test("speaks the listener's language", async () => {
  const { api } = await load({ language: "zh-CN" });
  await assert.rejects(() => api.remotePlay({ ids: ["ra.abc"], start: 0, position: 0 }), /Apple Music 无法播放这首歌/);
});

test("plugin.json and the locales ship, and every text and setting has its Chinese", async () => {
  const manifest = JSON.parse(await readFile(join(dist, "plugin.json"), "utf8"));
  assert.equal(manifest.main, "index.js");
  assert.equal(manifest.playback, "remote");
  assert.equal(manifest.minAppVersion, "0.1.23");
  // amhelper starts amdl-vz and the sign-in window itself; MyGo only ever starts amhelper.
  assert.deepEqual(manifest.permissions.process, ["bin/amhelper", "bin/amhelper.exe"]);
  const locale = JSON.parse(await readFile(join(dist, "locales/zh-CN.json"), "utf8")) as Record<string, string>;
  const source = await readFile(join(dist, "index.js"), "utf8");
  const texts = [...source.matchAll(/\bt\(\s*"((?:[^"\\]|\\.)*)"\s*,?\s*\)/g)].map((m) => JSON.parse(`"${m[1]}"`));
  const titles = (manifest.navigation as { title?: string }[]).map((n) => n.title).filter(Boolean);
  type Setting = {
    key: string;
    type?: string;
    label: string;
    help?: string;
    options?: { value: string; label: string }[];
  };
  const manifestSettings = manifest.settings as Setting[];
  const settings = manifestSettings.flatMap((s) => [s.label, s.help, ...(s.options ?? []).map((o) => o.label)]);
  assert.ok(texts.length > 15);
  for (const text of [...texts, ...titles, ...settings].filter(Boolean)) {
    assert.ok(locale[text!], `no Chinese for ${JSON.stringify(text)}`);
  }

  // Verify the new remote playback select settings are valid menus.
  const audioQuality = manifestSettings.find((s) => s.key === "audioQuality")!;
  assert.equal(audioQuality.type, "select");
  assert.deepEqual(
    audioQuality.options!.map((o) => o.value),
    ["", "lossless", "atmos-headphones", "atmos-speakers", "high", "efficient"],
  );
  const soundCheck = manifestSettings.find((s) => s.key === "soundCheck")!;
  assert.deepEqual(
    soundCheck.options!.map((o) => o.value),
    ["", "off"],
  );
  const matchSampleRate = manifestSettings.find((s) => s.key === "matchSampleRate")!;
  assert.deepEqual(
    matchSampleRate.options!.map((o) => o.value),
    ["", "off"],
  );
  assert.deepEqual(
    manifestSettings.map((s) => s.key),
    [
      "source",
      "audioQuality",
      "soundCheck",
      "matchSampleRate",
      "songCache",
      "listeningHistory",
      "wrapper",
      "wrapperKey",
      "wrapperAccount",
      "mediaUserToken",
    ],
  );
  const sourceSetting = manifestSettings.find((s) => s.key === "source")!;
  assert.deepEqual(
    sourceSetting.options!.map((o) => o.value),
    ["", "wrapper"],
  );
});
