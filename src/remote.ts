// MyGo Music `playback: "remote"` hooks driving amhelper --remote over JSONL stdio.
// Never auto-advances internally: on natural track EOF amhelper pushes an `ended`
// event, remoteState() returns null, and MyGo Music handles RepeatOne, RepeatAll,
// station feeds, and mixed-source queues cleanly.

import { type EndReason, onEnd, onPause, onResume, onSeek, onStart, sameOrigin } from "./activity.ts";
import { helperMissing, onHelperEvent, rpc } from "./amhelper.ts";
import { forgetAAC, type PlayStreamParams, resolvePlayParams } from "./playback.ts";
import { heard, originOf, playing } from "./prefetch.ts";
import type { Device, RemoteState } from "./types/music.ts";
import { codeOf, fail, t } from "./util.ts";

interface PlayResult {
  trackId: string;
  position: number;
  duration: number;
  prevTrackId?: string;
  prevPosition?: number;
  wasPlaying?: boolean;
  format?: { codec?: string; sampleRate?: number; bitDepth?: number };
}

interface PauseResult {
  trackId?: string;
  position: number;
  duration: number;
  wasPlaying?: boolean;
}

interface ResumeResult {
  trackId?: string;
  position: number;
  duration: number;
}

interface SeekResult {
  trackId?: string;
  from: number;
  position: number;
  duration: number;
  playing?: boolean;
}

interface HelperStateResult {
  playing: boolean;
  trackId?: string;
  position: number;
  duration: number;
  volume: number;
  device?: string;
  ended?: boolean;
}

let playGeneration = 0;
let activeTrackId = "";
let trackEnded = false;
let queueIds: string[] = [];
let queueIndex = -1;

onHelperEvent((ev) => {
  if (ev.event === "ended") {
    if (!activeTrackId || ev.trackId === activeTrackId) {
      trackEnded = true;
      activeTrackId = "";
    }
    void onEnd(ev.trackId, ev.position || ev.duration, "natural", ev.duration).catch(() => {});
  } else if (ev.event === "error") {
    console.log(`Apple Music: playback error${ev.trackId ? ` (${ev.trackId})` : ""}: ${ev.message}`);
  }
});

/** Resets remote playback queue state (for tests / sign-out). */
export function resetRemoteState(): void {
  playGeneration++;
  activeTrackId = "";
  trackEnded = false;
  queueIds = [];
  queueIndex = -1;
}

function classifySwitchReason(prevId: string, nextId: string, ids: string[], nextStart: number): EndReason {
  const prevOrigin = originOf(prevId);
  const nextOrigin = originOf(nextId);
  if (nextOrigin && !sameOrigin(prevOrigin, nextOrigin)) return "changed";
  const prevIdx =
    queueIds.length && queueIndex >= 0 && queueIds[queueIndex] === prevId ? queueIndex : ids.indexOf(prevId);
  if (prevIdx >= 0 && nextStart < prevIdx) return "prev";
  return "next";
}

function toRpcPayload(p: PlayStreamParams, extra: Record<string, unknown> = {}): Record<string, unknown> {
  const { kept: _kept, ...rest } = p;
  return { ...rest, ...extra };
}

async function sendPlay(trackId: string, positionMs: number, gen: number): Promise<PlayResult | null> {
  let params = await resolvePlayParams(trackId);
  if (gen !== playGeneration) return null;
  try {
    return await rpc<PlayResult>("play", toRpcPayload(params, { position: positionMs, generation: gen }));
  } catch (e) {
    if (gen !== playGeneration) return null;
    if (codeOf(e) === "setup" || codeOf(e) === "signIn") throw e;
    // FairPlay / lossless failed -> gracefully fall back to Widevine AAC-LC.
    if (params.kind === "alac") {
      console.log(`Apple Music: falling back to AAC for ${trackId}: ${(e as Error).message}`);
      params = await resolvePlayParams(trackId, true);
      if (gen !== playGeneration) return null;
      return await rpc<PlayResult>("play", toRpcPayload(params, { position: positionMs, generation: gen }));
    }
    // Stale cached AAC media URL -> forget cache and resolve fresh once.
    const helperCode = (e as { helperCode?: string }).helperCode;
    if (params.kind === "aac" && params.kept && helperCode === "media") {
      forgetAAC(trackId);
      params = await resolvePlayParams(trackId, true);
      if (gen !== playGeneration) return null;
      return await rpc<PlayResult>("play", toRpcPayload(params, { position: positionMs, generation: gen }));
    }
    throw e;
  }
}

function prefetchNext(nextId: string | undefined, gen: number): void {
  if (!nextId) return;
  void (async () => {
    try {
      const params = await resolvePlayParams(nextId);
      if (gen !== playGeneration) return;
      await rpc("prefetch", toRpcPayload(params));
    } catch {
      // Best-effort prefetch; errors surface if/when the track is actually played.
    }
  })();
}

export async function remotePlay({
  ids,
  start,
  position = 0,
}: {
  ids: string[];
  start: number;
  position?: number;
}): Promise<void> {
  const trackId = ids?.[start];
  if (!trackId) throw fail("unavailable", t("Apple Music won't play this song"));
  if (helperMissing()) {
    throw fail("unsupported", t("Playing Apple Music needs amhelper, which this platform's plugin lacks"));
  }
  const gen = ++playGeneration;
  trackEnded = false;
  const startPos = Math.max(0, Math.round(position ?? 0));
  const res = await sendPlay(trackId, startPos, gen);
  if (!res || gen !== playGeneration) return;

  if (res.prevTrackId && res.wasPlaying && res.prevTrackId !== trackId) {
    const reason = classifySwitchReason(res.prevTrackId, trackId, ids, start);
    void onEnd(res.prevTrackId, res.prevPosition ?? 0, reason).catch(() => {});
  }

  activeTrackId = trackId;
  queueIds = [...ids];
  queueIndex = start;
  heard();
  playing(trackId);
  void onStart(trackId, res.position ?? startPos, res.duration).catch(() => {});
  prefetchNext(ids[start + 1], gen);
}

export async function remotePause(): Promise<void> {
  const res = await rpc<PauseResult>("pause");
  if (res?.trackId && res.wasPlaying) {
    void onPause(res.trackId, res.position ?? 0, res.duration).catch(() => {});
  }
}

export async function remoteResume(): Promise<void> {
  const res = await rpc<ResumeResult>("resume");
  if (res?.trackId) {
    trackEnded = false;
    activeTrackId = res.trackId;
    void onResume(res.trackId, res.position ?? 0, res.duration).catch(() => {});
  }
}

export async function remoteSeek({ position }: { position: number }): Promise<void> {
  const target = Math.max(0, Math.round(position ?? 0));
  const res = await rpc<SeekResult>("seek", { position: target });
  if (res?.trackId && res.playing) {
    void onSeek(res.trackId, res.from ?? 0, res.position ?? target, res.duration).catch(() => {});
  }
}

export async function remoteVolume({ percent }: { percent: number }): Promise<void> {
  const clamped = Math.max(0, Math.min(100, Math.round(percent ?? 100)));
  await rpc("volume", { percent: clamped });
}

export async function remoteState(): Promise<RemoteState | null> {
  if (trackEnded) return null;
  const s = await rpc<HelperStateResult>("state");
  if (!s || s.ended || !s.trackId) {
    if (s?.ended) {
      trackEnded = true;
      activeTrackId = "";
    }
    return null;
  }
  activeTrackId = s.trackId;
  return {
    playing: !!s.playing,
    trackId: s.trackId,
    position: s.position ?? 0,
    duration: s.duration ?? 0,
    volume: s.volume ?? 100,
    device: s.device,
  };
}

export async function remoteDevices(): Promise<Device[]> {
  const res = await rpc<{ devices?: Device[] }>("devices");
  return res?.devices ?? [];
}

export async function remoteUse({ deviceId }: { deviceId: string }): Promise<void> {
  await rpc("useDevice", { deviceId });
}
