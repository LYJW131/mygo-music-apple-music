// Apple Music, for MyGo Music (`playback: "remote"`).
// Catalog, library, playlists, charts, recommendations, stations, and synced
// lyrics come from Apple Music's web-player API; playback, FairPlay/Widevine
// decryption, Sound Check loudness, macOS hardware sample-rate switching, and
// dual-mode local/remote wrapper management run in the bundled pure-Go
// `bin/amhelper --remote` engine.

import * as acc from "./account.ts";
import { forgetLegacySource, reconfigure } from "./amhelper.ts";
import { foreground } from "./background.ts";
import * as br from "./browse.ts";
import * as lib from "./library.ts";
import { forgetLossless } from "./lossless.ts";
import * as ly from "./lyrics.ts";
import * as pg from "./pages.ts";
import { heard, wake } from "./prefetch.ts";
import * as rem from "./remote.ts";
import * as se from "./search.ts";
import * as st from "./stations.ts";
import { stopWarming, warmLibrary } from "./warmup.ts";
import { notHeld } from "./wrapperaccount.ts";

function asked<P, R>(fn: (params: P) => R | Promise<R>, wakes = true): (params: P) => Promise<R> {
  const call = foreground(fn);
  return (params: P) => {
    warmLibrary();
    if (wakes) wake();
    return call(params);
  };
}

export const account = asked(acc.account);
export const signIn = asked(() => {
  stopWarming();
  return acc.signIn();
});
export const signOut = asked(() => {
  stopWarming();
  acc.signOut();
});

const HELPER_CONFIG_KEYS = new Set([
  "audioQuality",
  "losslessQuality",
  "soundCheck",
  "matchSampleRate",
  "source",
  "wrapper",
  "wrapperKey",
  "wrapperAccount",
  "mediaUserToken",
  "listeningHistory",
  "songCache",
]);

export const setSetting = asked(async (p: { key: string; value: string }) => {
  if (p.key === "source") forgetLegacySource();
  if (p.key === "wrapper" || p.key === "wrapperKey" || p.key === "source") {
    acc.retryWrapper();
    forgetLossless();
  }
  if (p.key === "audioQuality" || p.key === "losslessQuality") {
    forgetLossless();
  }
  if (p.key === "mediaUserToken") {
    stopWarming();
    acc.useGivenToken();
  }
  if (
    p.key === "wrapper" ||
    p.key === "wrapperKey" ||
    p.key === "wrapperAccount" ||
    p.key === "mediaUserToken" ||
    p.key === "source"
  ) {
    stopWarming();
    acc.retryWrapper();
    try {
      await acc.useWrapperAccount();
    } catch (e) {
      if (p.key === "wrapperAccount" && notHeld(e)) throw e;
    }
  }
  if (HELPER_CONFIG_KEYS.has(p.key)) {
    await reconfigure();
  }
});

export const home = asked(br.home);
export const browse = asked(br.browse);
export const recent = asked(lib.recent);
export const liked = asked((p: { offset?: number }) => lib.liked(p));
export const isLiked = asked(lib.isLiked);
export const like = asked(lib.like);
export const savedAlbums = asked((p: { offset?: number }) => lib.savedAlbums(p));
export const saveAlbum = asked(lib.saveAlbum);
export const savePlaylist = asked(lib.savePlaylist);
export const createPlaylist = asked(lib.createPlaylist);
export const addToPlaylist = asked(lib.addToPlaylist);
export const renamePlaylist = asked(lib.renamePlaylist);
export const deletePlaylist = asked(lib.deletePlaylist);
export const removeFromPlaylist = asked(lib.removeFromPlaylist);
export const movePlaylistTrack = asked(lib.movePlaylistTrack);
export const playlists = asked(async () => {
  const lists = await lib.playlists();
  warmLibrary(1000);
  return lists;
});
export const lyrics = asked((p: { id: string }) => {
  heard();
  return ly.lyrics(p);
}, false);
export const album = asked(pg.album);
export const artist = asked(pg.artist);
export const playlist = asked(pg.playlist);
export const search = asked(se.search);
export const suggest = asked(se.suggest);
export const stations = asked(() => st.stations());
export const stationNext = asked(st.stationNext);

// MyGo Music `playback: "remote"` hooks (no `stream` or `played` exports).
export const remotePlay = asked(rem.remotePlay, false);
export const remotePause = asked(rem.remotePause, false);
export const remoteResume = asked(rem.remoteResume, false);
export const remoteSeek = asked(rem.remoteSeek, false);
export const remoteVolume = asked(rem.remoteVolume, false);
export const remoteState = () => rem.remoteState();
export const remoteDevices = asked(() => rem.remoteDevices(), false);
export const remoteUse = asked(rem.remoteUse, false);
