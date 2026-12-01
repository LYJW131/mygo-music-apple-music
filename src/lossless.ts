// FairPlay stream selection, trait lookup, Widevine licensing and caching are
// in amhelper now. These exports keep the browsing/wake policy in TypeScript,
// where wrapper availability is already known.

import { type AudioQuality, currentAudioQuality, hasWrapper, helperMissing, rpc, warmHelper } from "./amhelper.ts";
import { UA } from "./constants.ts";

export { hasWrapper };

/** Whether the current quality asks amhelper for a FairPlay stream first. */
export function wantsFairPlay(quality: AudioQuality = currentAudioQuality()): boolean {
  return quality !== "high";
}

/** Kept for settings-change hooks: resolution state is keyed by quality in the helper. */
export function forgetLossless(): void {}

export function warmLossless(): void {
  if (hasWrapper()) warmHelper();
}

const WAKE_EVERY = 5 * 60 * 1000;
let wokeAt = -Infinity;

/** Wakes the remote wrapper VM after idle shutdown, without logging its address. */
export function wakeWrapper(): void {
  if (!hasWrapper() || helperMissing() || Date.now() - wokeAt < WAKE_EVERY) return;
  wokeAt = Date.now();
  void rpc("wake").catch(() => {});
  for (const url of ["https://play.itunes.apple.com/", "https://aod-ssl.itunes.apple.com/"]) {
    fetch(url, { method: "HEAD", headers: { "User-Agent": UA } })
      .then((r) => r.body?.cancel())
      .catch(() => {});
  }
}
