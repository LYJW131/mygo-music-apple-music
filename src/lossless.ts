// FairPlay stream selection, trait lookup, decryption, and caching all run
// natively inside amhelper (amcore-hiro-go). This module keeps the lightweight
// TypeScript policy helpers.

import { type AudioQuality, currentAudioQuality, warmHelper } from "./amhelper.ts";

/** Whether the requested quality asks for FairPlay lossless/Atmos/HE-AAC first. */
export function wantsFairPlay(quality: AudioQuality = currentAudioQuality()): boolean {
  return quality !== "high";
}

/** Kept for settings-change hooks: resolution state is keyed by quality in amhelper. */
export function forgetLossless(): void {}

/** Starts amhelper ahead of playback so the native engine is already warm. */
export function warmLossless(): void {
  warmHelper();
}
