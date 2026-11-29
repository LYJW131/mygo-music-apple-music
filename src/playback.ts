// Resolving playable stream parameters for amhelper --remote:
// - FairPlay HLS (ALAC Hi-Res/Lossless, Dolby Atmos binaural/downmix, HE-AAC)
// - Widevine AAC-LC 256 kbps via webPlayback + amhelper's widevineChallenge/widevineKeys
// - User-uploaded library songs (.m4a on Apple's blobstore)

import { knownDuration } from "./activity.ts";
import { currentAudioQuality, hasWrapper, helperHello, rpc } from "./amhelper.ts";
import { request } from "./api.ts";
import { LICENSE, PLAYBACK, UA, WIDEVINE_SYSTEM } from "./constants.ts";
import { audioOf, qualitySpec, wantsFairPlay } from "./lossless.ts";
import { needAccount } from "./session.ts";
import type { LicenseBody, WebPlaybackBody } from "./types/apple.ts";
import { fail, isCatalogID, isLibrarySong, t } from "./util.ts";

const signInAgain = () => fail("signIn", t("Apple Music didn't accept the sign-in. Sign in again."));

export interface PlayStreamParams {
  trackId: string;
  kind: "alac" | "aac" | "upload";
  enhancedHls?: string;
  aacUrl?: string;
  aacKeyHex?: string;
  uploadUrl?: string;
  uploadCookies?: string;
  duration?: number;
  codec?: string;
  maxRate?: number;
  maxBits?: number;
  kept?: boolean;
}

/** The web player's playlist of the song: its encrypted .mp4 and its Widevine key. */
async function webPlayback(id: string): Promise<string> {
  needAccount();
  const body = await request<WebPlaybackBody>(PLAYBACK, {
    method: "POST",
    body: { salableAdamId: id, language: "en-US" },
    userHeader: "X-Apple-Music-User-Token",
  });
  if (body?.failureType) {
    const code = String(body.failureType);
    if (code === "2002") throw signInAgain();
    if (code === "3076" || code === "3077") {
      throw fail("unavailable", t("This song isn't available in your country or region"));
    }
    const why = `${code}${body.customerMessage ? `: ${body.customerMessage}` : ""}`;
    throw fail("unavailable", `${t("Apple Music won't play this song")} (${why})`);
  }
  const song = body?.songList?.[0];
  if (!song) throw fail("unavailable", t("Apple Music won't play this song"));
  const playlist = song["hls-playlist-url"] || song.assets?.find((a) => a.flavor === "28:ctrp256")?.URL;
  if (!playlist) throw fail("unavailable", t("Apple Music has no AAC of this song"));
  return playlist;
}

/** The link Apple answers for the uploaded library track id, good for a day. */
export async function uploadLink(id: string): Promise<string> {
  needAccount();
  const body = await request<WebPlaybackBody>(PLAYBACK, {
    method: "POST",
    body: { universalLibraryId: id, isLibrary: true, language: "en-US" },
    userHeader: "X-Apple-Music-User-Token",
  });
  if (body?.failureType) {
    const code = String(body.failureType);
    if (code === "2002") throw signInAgain();
    const why = `${code}${body.customerMessage ? `: ${body.customerMessage}` : ""}`;
    throw fail("unavailable", `${t("Apple Music won't play this song")} (${why})`);
  }
  for (const song of body?.songList ?? []) {
    for (const a of song.assets ?? []) {
      if (a.metadata?.fileExtension === "m4a" && a.URL && /^https:\/\/[^/]+\.blobstore\.apple\.com\//.test(a.URL)) {
        return a.URL;
      }
    }
  }
  throw fail("unavailable", t("Apple Music won't play this song"));
}

function m3u8Attributes(line: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const m of line.matchAll(/([A-Z0-9-]+)=("[^"]*"|[^,]*)/g)) out[m[1]] = m[2].replace(/^"|"$/g, "");
  return out;
}

interface Media {
  media: string;
  keyURI: string;
  kidB64: string;
  seconds: number;
}

async function mediaOf(playlistURL: string): Promise<Media> {
  const text = await (await fetch(playlistURL, { headers: { "User-Agent": UA } })).text();
  let keyURI = "";
  let mapURI = "";
  let seconds = 0;
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (line.startsWith("#EXTINF:")) {
      seconds += parseFloat(line.slice(8)) || 0;
    } else if (line.startsWith("#EXT-X-KEY:")) {
      const a = m3u8Attributes(line.slice(11));
      const widevine = (a.KEYFORMAT ?? "").toLowerCase().includes(WIDEVINE_SYSTEM);
      if (a.URI && (widevine || !keyURI)) keyURI = a.URI;
    } else if (line.startsWith("#EXT-X-MAP:")) {
      const a = m3u8Attributes(line.slice(11));
      if (a.URI) mapURI = new URL(a.URI, playlistURL).toString();
    }
  }
  if (!mapURI || !keyURI) throw fail("unavailable", t("Apple Music has no AAC of this song"));
  const comma = keyURI.indexOf(",");
  const kidB64 = comma >= 0 ? keyURI.slice(comma + 1) : "";
  if (!kidB64) throw fail("unavailable", t("Apple Music has no AAC of this song"));
  return {
    media: mapURI,
    keyURI,
    kidB64,
    seconds: Math.round(seconds * 1e5) / 1e5,
  };
}

/** The song's Widevine content key in hex, using amhelper's Go Widevine L3 CDM. */
async function contentKey(id: string, keyURI: string, kidB64: string): Promise<string> {
  const { sessionId, challenge } = await rpc<{ sessionId: string; challenge: string }>("widevineChallenge", {
    kid: kidB64,
  });
  const body = await request<LicenseBody>(LICENSE, {
    method: "POST",
    body: {
      challenge,
      uri: keyURI,
      "key-system": "com.widevine.alpha",
      adamId: id,
      isLibrary: false,
      "user-initiated": true,
    },
    userHeader: "X-Apple-Music-User-Token",
  });
  if (body?.failureType) {
    const code = String(body.failureType);
    if (code === "2002") throw signInAgain();
    throw fail("unavailable", `${t("Apple Music won't play this song")} (${code})`);
  }
  if (!body?.license) throw new Error(`${t("Apple Music sent no license")} (status ${body?.status})`);
  const { keyHex } = await rpc<{ keyHex: string }>("widevineKeys", {
    sessionId,
    license: body.license,
  });
  if (!keyHex) throw new Error(t("Apple Music sent no key for this song"));
  return keyHex;
}

const KEYS_KEPT = 3000;

interface Kept {
  m: string;
  k: string;
  s?: number;
}

export interface ResolvedAAC {
  media: string;
  key: string;
  seconds: number;
  kept: boolean;
}

let keptSongs: Record<string, Kept> | null = null;

function kept(): Record<string, Kept> {
  keptSongs ??= host.storage.get<Record<string, Kept>>("resolved") ?? {};
  return keptSongs;
}

function remember(id: string, media: string, key: string, seconds: number): void {
  const all = kept();
  delete all[id];
  all[id] = { m: media, k: key, s: seconds };
  const ids = Object.keys(all);
  for (let i = 0; i < ids.length - KEYS_KEPT; i++) delete all[ids[i]];
  host.storage.set("resolved", all);
}

export function forgetAAC(id: string): void {
  const all = kept();
  if (all[id]) {
    delete all[id];
    host.storage.set("resolved", all);
  }
}

const resolving = new Map<string, Promise<ResolvedAAC>>();

/** Whether the song's AAC stream is worked out already, or being worked out. */
export const resolvedOrResolving = (id: string): boolean => !!kept()[id]?.s || resolving.has(id);

/** Resolves (or returns cached) AAC-LC media URL, Widevine hex key, and duration in seconds. */
export function resolveAAC(id: string): Promise<ResolvedAAC> {
  const song = kept()[id];
  if (song?.s) return Promise.resolve({ media: song.m, key: song.k, seconds: song.s, kept: true });
  let job = resolving.get(id);
  if (!job) {
    job = (async () => {
      const { media, keyURI, kidB64, seconds } = await mediaOf(await webPlayback(id));
      const key = song && song.m === media ? song.k : await contentKey(id, keyURI, kidB64);
      remember(id, media, key, seconds);
      return { media, key, seconds, kept: false };
    })();
    resolving.set(id, job);
    job.finally(() => resolving.delete(id)).catch(() => {});
  }
  return job;
}

/** Resolves the stream parameters for `id` to hand to `amhelper` `play` / `prefetch`. */
export async function resolvePlayParams(id: string, forceAAC = false): Promise<PlayStreamParams> {
  if (isLibrarySong(id)) {
    const uploadUrl = await uploadLink(id);
    return { trackId: id, kind: "upload", uploadUrl, duration: knownDuration(id) || undefined };
  }
  if (!isCatalogID(id)) {
    throw fail("unavailable", t("Apple Music won't play this song"));
  }
  needAccount();
  const quality = currentAudioQuality();
  if (!forceAAC && wantsFairPlay(quality)) {
    // Ensure hello ran so `hasWrapper()` knows whether local wrapper is supported.
    await helperHello().catch(() => {});
    if (hasWrapper()) {
      const a = await audioOf(id).catch(() => null);
      const spec = qualitySpec(quality);
      const needsLossless = quality === "hires" || quality === "lossless";
      const needsAtmos = quality === "atmos-headphones" || quality === "atmos-speakers";
      const supported = (!needsLossless || !a || a.lossless) && (!needsAtmos || !a || a.atmos);
      if (supported) {
        return {
          trackId: id,
          kind: "alac",
          enhancedHls: a?.master ?? "",
          codec: spec.codec,
          maxRate: spec.maxRate,
          maxBits: spec.maxBits,
          duration: knownDuration(id) || undefined,
        };
      }
    }
  }
  const song = await resolveAAC(id);
  return {
    trackId: id,
    kind: "aac",
    aacUrl: song.media,
    aacKeyHex: song.key,
    duration: Math.round(song.seconds * 1000) || knownDuration(id) || undefined,
    kept: song.kept,
  };
}
