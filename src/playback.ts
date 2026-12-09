// Playback stream resolution lives in amhelper (amcore-hiro-go/playback). What
// remains here is the tiny bit the TypeScript control plane needs: which kind
// of Apple Music ID a track is, and which quality setting to ask for.

import { type AudioQuality, currentAudioQuality } from "./amhelper.ts";
import { isCatalogID, isLibrarySong, fail, t } from "./util.ts";

export type StreamKind = "catalog" | "library" | "upload";

export interface PlayStreamParams {
  trackId: string;
  kind: StreamKind;
  quality: AudioQuality;
}

export function streamKind(id: string): StreamKind {
  if (isLibrarySong(id)) return "upload";
  if (isCatalogID(id)) return "catalog";
  throw fail("unavailable", t("Apple Music won't play this song"));
}

/** The small resolution request the helper turns into a playable stream. */
export function playParams(id: string, quality: AudioQuality = currentAudioQuality()): PlayStreamParams {
  return { trackId: id, kind: streamKind(id), quality };
}
