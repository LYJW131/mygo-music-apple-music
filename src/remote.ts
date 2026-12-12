// MyGo Music `playback: "remote"` hooks driving amhelper --remote over JSONL stdio.
// The host owns the queue by default. Its remote API passes only tracks of
// this source, so the user explicitly chooses continuous playback for queues
// containing just Apple Music songs.

import { helperMissing, onHelperEvent, rpc } from "./amhelper.ts";
import { type PlayStreamParams, playParams, streamKind } from "./playback.ts";
import { type Origin, originOf, playing } from "./prefetch.ts";
import { needAccount } from "./session.ts";
import type { Device, RemoteState } from "./types/music.ts";
import { fail, t } from "./util.ts";

interface PlayResult {
  activation?: number;
  trackId: string;
  position: number;
  duration: number;
  prevTrackId?: string;
  prevPosition?: number;
  wasPlaying?: boolean;
  format?: { codec?: string; sampleRate?: number; bitDepth?: number };
}

interface ResumeResult {
  trackId?: string;
  position: number;
  duration: number;
}

interface HelperStateResult {
  activation?: number;
  failed?: boolean;
  playing: boolean;
  trackId?: string;
  position: number;
  duration: number;
  volume: number;
  device?: string;
  ended?: boolean;
}

type EndReason = "natural" | "next" | "prev" | "changed" | "other";

const END_REASON_CODES: Record<EndReason, number> = {
  other: 1,
  next: 2,
  natural: 7,
  prev: 14,
  changed: 5,
};

const sameOrigin = (a: Origin | undefined, b: Origin | undefined): boolean =>
  !!a && !!b && a.type === b.type && JSON.stringify(a.ids ?? {}) === JSON.stringify(b.ids ?? {});

let playGeneration = 0;
let activation = 0;
let activeTrackId = "";
let trackEnded = false;
let interruptedAt: number | undefined;
let queueIds: string[] = [];
let queueIndex = -1;

onHelperEvent((ev) => {
  if (ev.event === "transitioned") {
    if (!activation || ev.after !== activation || ev.trackId !== queueIds[queueIndex + 1]) return;
    activation = ev.activation;
    interruptedAt = undefined;
    activeTrackId = ev.trackId;
    trackEnded = false;
    queueIndex++;
    playing(ev.trackId);
    prefetchNext(queueIds[queueIndex + 1], playGeneration);
  } else if (ev.event === "ended") {
    if (ev.activation && activation !== ev.activation) return;
    if (!activeTrackId || ev.trackId === activeTrackId) {
      trackEnded = true;
      activeTrackId = "";
    }
  } else if (ev.event === "error") {
    if (ev.activation && (ev.activation !== activation || ev.trackId !== activeTrackId)) return;
    if (ev.activation) interruptedAt = ev.position ?? 0;
    console.log(`Apple Music: playback error${ev.trackId ? ` (${ev.trackId})` : ""}: ${ev.message}`);
  }
});

/** Resets remote playback queue state (for tests / sign-out). */
export function resetRemoteState(): void {
  playGeneration++;
  activation = 0;
  activeTrackId = "";
  trackEnded = false;
  interruptedAt = undefined;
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
  return { ...p, ...extra };
}

async function sendPlay(
  trackId: string,
  positionMs: number,
  gen: number,
  prevEndReason = 0,
): Promise<PlayResult | null> {
  const params = playParams(trackId);
  const activity = originOf(trackId);
  const res = await rpc<PlayResult>(
    "play",
    toRpcPayload(params, { position: positionMs, generation: gen, prevEndReason, ...(activity ? { activity } : {}) }),
  );
  if (gen !== playGeneration) return null;
  return res;
}

/** Changing the policy or join cancels the helper's old slot. Re-arm the
 * same next song under the new settings without restarting this one. */
export function refreshNext(): void {
  if (
    activation &&
    interruptedAt === undefined &&
    !trackEnded &&
    queueIndex >= 0 &&
    activeTrackId === queueIds[queueIndex]
  ) {
    prefetchNext(queueIds[queueIndex + 1], playGeneration);
  }
}

function prefetchNext(nextId: string | undefined, gen: number): void {
  if (!nextId || activeTrackId.startsWith("ra.") || nextId.startsWith("ra.")) return;
  void (async () => {
    try {
      const params = playParams(nextId);
      if (gen !== playGeneration) return;
      // Repeated IDs are ambiguous to the host, which follows a change
      // by looking up the first matching ID in its queue.
      const mode = host.setting("transitions");
      const unique = queueIds.indexOf(nextId) === queueIds.lastIndexOf(nextId);
      const join =
        activation && unique && nextId !== activeTrackId && ["gapless", "3", "6", "9"].includes(mode)
          ? { after: activation, overlapMs: mode === "gapless" ? 0 : Number(mode) * 1000 }
          : undefined;
      const activity = join && originOf(nextId);
      await rpc(
        "prefetch",
        toRpcPayload(params, { generation: gen, ...(join ? { join } : {}), ...(activity ? { activity } : {}) }),
      );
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
  streamKind(trackId); // an ID that can never play is unavailable even signed out
  needAccount();
  if (helperMissing()) {
    throw fail("unsupported", t("Playing Apple Music needs amhelper, which this platform's plugin lacks"));
  }
  const previous = activeTrackId;
  const prevReason =
    previous && previous !== trackId ? END_REASON_CODES[classifySwitchReason(previous, trackId, ids, start)] : 0;
  const gen = ++playGeneration;
  activation = 0;
  trackEnded = false;
  const startPos = trackId.startsWith("ra.") ? 0 : Math.max(0, Math.round(position ?? 0));
  const res = await sendPlay(trackId, startPos, gen, prevReason);
  if (!res || gen !== playGeneration) return;

  interruptedAt = undefined;
  activation = res.activation ?? 0;
  activeTrackId = trackId;
  queueIds = [...ids];
  queueIndex = start;
  playing(trackId);
  prefetchNext(ids[start + 1], gen);
}

export async function remotePause(): Promise<void> {
  await rpc("pause");
}

export async function remoteResume(): Promise<void> {
  if (interruptedAt !== undefined && activeTrackId === queueIds[queueIndex]) {
    return remotePlay({ ids: queueIds, start: queueIndex, position: interruptedAt });
  }
  const res = await rpc<ResumeResult>("resume");
  if (res?.trackId) {
    trackEnded = false;
    activeTrackId = res.trackId;
  }
}

export async function remoteSeek({ position }: { position: number }): Promise<void> {
  const target = Math.max(0, Math.round(position ?? 0));
  await rpc("seek", { position: target });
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
  if (s.failed && s.activation === activation && activeTrackId === s.trackId) {
    interruptedAt = s.position ?? 0;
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
