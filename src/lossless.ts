// Lossless, Dolby Atmos, and HE-AAC metadata & wrapper waking.
// Tracks each catalog song's audioTraits and extendedAssetUrls.enhancedHls so
// playback can pass the catalog master playlist straight to amhelper without an
// extra round-trip, and fall back to AAC immediately for non-lossless songs.

import { type AudioQuality, currentAudioQuality, hasWrapper, helperMissing, rpc, warmHelper } from "./amhelper.ts";
import { catalog, first } from "./api.ts";
import type { Attributes } from "./types/apple.ts";

export { hasWrapper };

export interface AudioInfo {
  lossless: boolean;
  hiRes: boolean;
  atmos: boolean;
  master?: string;
}

const audio = new Map<string, AudioInfo>();
const AUDIO_MOST = 5000;

/** Notes what a catalog song says of its audio. */
export function noteAudio(id: string, a: Attributes): void {
  if (!a.audioTraits) return;
  audio.delete(id);
  audio.set(id, {
    lossless: a.audioTraits.includes("lossless"),
    hiRes: a.audioTraits.includes("hi-res-lossless"),
    atmos: a.audioTraits.includes("atmos"),
    master: a.extendedAssetUrls?.enhancedHls,
  });
  if (audio.size > AUDIO_MOST) audio.delete(audio.keys().next().value!);
}

/**
 * Learns what the catalog says of these songs' audio, in one request for up
 * to 300: songs a page lists from the library come without it.
 */
export async function learnAudio(ids: string[]): Promise<void> {
  const missing = [...new Set(ids)].filter((id) => !audio.has(id));
  for (let i = 0; i < missing.length; i += 300) {
    const body = await catalog("/songs", {
      ids: missing.slice(i, i + 300).join(","),
      "fields[songs]": "audioTraits,extendedAssetUrls",
    });
    for (const song of body?.data ?? []) if (song.attributes) noteAudio(song.id, song.attributes);
  }
}

export async function audioOf(id: string): Promise<AudioInfo | null> {
  if (!audio.has(id)) {
    const song = first(await catalog(`/songs/${id}`, { "fields[songs]": "audioTraits,extendedAssetUrls" }));
    if (song?.attributes) noteAudio(id, song.attributes);
  }
  return audio.get(id) ?? null;
}

export interface QualitySpec {
  codec: string;
  maxRate: number;
  maxBits: number;
}

export function qualitySpec(quality: AudioQuality = currentAudioQuality()): QualitySpec {
  switch (quality) {
    case "hires":
      return { codec: "alac", maxRate: 192000, maxBits: 24 };
    case "lossless":
      return { codec: "alac", maxRate: 48000, maxBits: 24 };
    case "atmos-headphones":
      return { codec: "aac-binaural", maxRate: 0, maxBits: 0 };
    case "atmos-speakers":
      return { codec: "aac-downmix", maxRate: 0, maxBits: 0 };
    case "efficient":
      return { codec: "he", maxRate: 0, maxBits: 0 };
    case "high":
    default:
      return { codec: "aac", maxRate: 0, maxBits: 0 };
  }
}

/** Whether the selected audio quality uses FairPlay HLS via the wrapper. */
export function wantsFairPlay(quality: AudioQuality = currentAudioQuality()): boolean {
  return quality !== "high";
}

/** Clears cached audio hints when playback settings change. */
export function forgetLossless(): void {
  audio.clear();
}

/** Starts amhelper ahead of the first song, if it's going to be wanted. */
export function warmLossless(): void {
  if (hasWrapper()) warmHelper();
}

const WAKE_EVERY = 60 * 1000;
let wokeAt = 0;

/** Wakes the remote wrapper ahead of the songs while browsing. */
export function wakeWrapper(): void {
  if (!hasWrapper() || helperMissing() || Date.now() - wokeAt < WAKE_EVERY) return;
  wokeAt = Date.now();
  void rpc("wake").catch(() => {});
}
