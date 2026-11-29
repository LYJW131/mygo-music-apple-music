// Plays, reported to Apple as the web player at music.apple.com reports them,
// so what's played here shows in Recently Played and counts toward Replay and
// recommendations. Ported from Ringo's MusicKit activity state machine: tracks
// exact start, pause (3), resume, scrub begin/end (12/13), skip forward (2),
// skip backward (14), changed item (5), and natural end (7) events driven by
// the remote playback engine.

import { catalog, first, request, storefront } from "./api.ts";
import { UA } from "./constants.ts";
import { originOf, type Origin } from "./prefetch.ts";
import { developerToken, signedIn, userToken } from "./session.ts";
import { isCatalogID } from "./util.ts";

const ACTIVITY = "https://universal-activity-service.itunes.apple.com/play";

// MusicKit's codes: an event is a start or an end, and an end has a reason.
export const PLAY_END = 0;
export const PLAY_START = 1;

export const END_OTHER = 1;
export const END_SKIPPED_FORWARDS = 2;
export const END_PAUSED = 3;
export const END_CHANGED_ITEM = 5;
export const END_NATURAL_END = 7;
export const END_SCRUB_BEGIN = 12;
export const END_SCRUB_END = 13;
export const END_SKIPPED_BACKWARDS = 14;
export const END_EXITED = 17;

const ITUNES_STORE_CONTENT = 1;
const WEB_APP = 16;
const HINT_NOT_SPECIFIED = 0;
const HINT_CONTAINER_CHANGED = 1;
const DEFAULT_FEATURE = "music_kit-integration";
const BUILD = "AppleMusic/1.0 macOS/10.15.7 model/MacIntel build/2644.9.0-external";
const PLAY_MODE = { "auto-play-mode": 0, "repeat-play-mode": 0, "shuffle-play-mode": 0 };

export type EndReason = "natural" | "next" | "prev" | "changed" | "other";

const END_REASON_CODES: Record<EndReason, number> = {
  natural: END_NATURAL_END,
  next: END_SKIPPED_FORWARDS,
  prev: END_SKIPPED_BACKWARDS,
  changed: END_CHANGED_ITEM,
  other: END_OTHER,
};

// Songs' lengths, from the pages they were listed on, as MyGo passes only an ID.
const durations = new Map<string, number>();

export function noteDuration(id: string, ms: number | undefined): void {
  if (!ms || !isCatalogID(id)) return;
  durations.delete(id);
  durations.set(id, ms);
  if (durations.size > 3000) durations.delete(durations.keys().next().value!);
}

export function knownDuration(id: string): number {
  return durations.get(id) ?? 0;
}

/** Whether plays are reported: unless the setting says off. */
export const reporting = (): boolean => !/^(off|no|false|0)$/i.test(host.setting("listeningHistory").trim());

/** The 16 hex digits each event has of its own. */
function persistentID(): string {
  return Array.from({ length: 16 }, () => Math.floor(Math.random() * 16).toString(16)).join("");
}

/** Position rounded down to whole seconds in ms, as MusicKit expects. */
const whole = (ms: number): number => Math.floor(Math.max(0, ms) / 1000) * 1000;

export const sameOrigin = (a: Origin | undefined, b: Origin | undefined): boolean =>
  JSON.stringify(a?.ids ?? null) === JSON.stringify(b?.ids ?? null);

interface Told {
  id: string;
  playing: boolean;
  pos: number;
  origin?: Origin;
  duration: number;
}

interface PlayEvent {
  type: number;
  song: string;
  at: number;
  token: string;
  duration: number;
  origin?: Origin;
  start: number;
  end?: number;
  reason?: number;
  hint?: number;
}

let reported: Told = { id: "", playing: false, pos: 0, duration: 0 };
let hasLastOrigin = false;
let lastOrigin: Origin | undefined;

const outbox: PlayEvent[] = [];
let sending: Promise<void> | null = null;

/** Resets local reporting state (e.g. on sign-out or tests). */
export function resetActivity(): void {
  reported = { id: "", playing: false, pos: 0, duration: 0 };
  hasLastOrigin = false;
  lastOrigin = undefined;
}

/** A song's length: as listed, or from the catalog, for one MyGo plays without listing it first. */
async function lengthOf(id: string): Promise<number> {
  const known = durations.get(id);
  if (known) return known;
  try {
    const ms = first(await catalog(`/songs/${id}`)).attributes?.durationInMillis ?? 0;
    noteDuration(id, ms);
    return ms;
  } catch {
    return 0;
  }
}

async function body(e: PlayEvent): Promise<Record<string, unknown>> {
  const duration = e.duration > 0 ? e.duration : await lengthOf(e.song);
  const out: Record<string, unknown> = {
    "build-version": BUILD,
    "developer-token": await developerToken(),
    "user-token": e.token,
    "user-agent": UA,
    "event-type": e.type,
    type: ITUNES_STORE_CONTENT,
    "media-type": 0,
    "container-type": e.origin?.type ?? 0,
    "feature-name": e.origin?.feature ?? DEFAULT_FEATURE,
    ids: { "subscription-adam-id": e.song },
    "media-duration-in-milliseconds": duration,
    "persistent-id": persistentID(),
    "play-mode": PLAY_MODE,
    "private-enabled": false,
    "sb-enabled": true,
    "siri-initiated": false,
    "internal-build": false,
    "source-type": WEB_APP,
    "store-front": await storefront(),
    offline: false,
    "utc-offset-in-seconds": -new Date().getTimezoneOffset() * 60,
    "start-position-in-milliseconds": e.start,
  };
  if (e.origin) out["container-ids"] = e.origin.ids;
  if (e.type === PLAY_START) {
    out["event-reason-hint-type"] = e.hint ?? HINT_NOT_SPECIFIED;
  } else {
    const endPos = e.end ?? 0;
    out["end-position-in-milliseconds"] = duration > 0 ? Math.min(endPos, duration) : endPos;
    out["end-reason-type"] = e.reason ?? END_OTHER;
  }
  out["milliseconds-since-play"] = Math.max(Date.now() - e.at, 0);
  return out;
}

function drain(): Promise<void> {
  sending ??= (async () => {
    try {
      for (let e = outbox.shift(); e; e = outbox.shift()) {
        try {
          const data = [await body(e)];
          await request(ACTIVITY, { method: "POST", body: { client_id: "JSCLIENT", event_type: "JSPLAY", data } });
        } catch (err) {
          console.log(`Apple Music: reporting a play: ${(err as Error).message}`);
        }
      }
    } finally {
      sending = null;
    }
  })();
  return sending;
}

async function flush(): Promise<void> {
  while (sending) await sending;
  if (outbox.length) await drain();
}

function enqueue(e: PlayEvent): void {
  outbox.push(e);
  hasLastOrigin = true;
  lastOrigin = e.origin;
  void drain();
}

function resolveDuration(id: string, durationMs?: number): number {
  if (durationMs && durationMs > 0) {
    noteDuration(id, durationMs);
    return durationMs;
  }
  return durations.get(id) ?? 0;
}

/** Reports that track `id` started (or resumed) playing at `positionMs`. */
export async function onStart(id: string, positionMs: number, durationMs?: number, resumed = false): Promise<void> {
  const token = userToken();
  const on = !!token && signedIn() && reporting() && isCatalogID(id);
  if (!on) {
    reported = { id: "", playing: false, pos: 0, duration: 0 };
    return;
  }
  const duration = resolveDuration(id, durationMs);
  const origin = originOf(id);
  const isResume = resumed && reported.id === id && !reported.playing;
  const hint =
    !isResume && origin && (!hasLastOrigin || !sameOrigin(origin, lastOrigin))
      ? HINT_CONTAINER_CHANGED
      : HINT_NOT_SPECIFIED;
  const pos = whole(positionMs);
  enqueue({
    type: PLAY_START,
    song: id,
    at: Date.now(),
    token,
    duration,
    origin,
    start: pos,
    hint,
  });
  reported = { id, playing: true, pos, origin, duration };
  await flush();
}

/** Reports that track `id` paused at `positionMs` (`END_PAUSED = 3`). */
export async function onPause(id: string, positionMs: number, durationMs?: number): Promise<void> {
  const token = userToken();
  if (!token || !reporting() || !isCatalogID(id)) {
    reported = { id: "", playing: false, pos: 0, duration: 0 };
    return;
  }
  if (reported.id !== id || !reported.playing) return;
  const duration = resolveDuration(id, durationMs || reported.duration);
  const end = whole(positionMs);
  enqueue({
    type: PLAY_END,
    song: id,
    at: Date.now(),
    token,
    duration,
    origin: reported.origin,
    start: reported.pos,
    end,
    reason: END_PAUSED,
  });
  reported = { ...reported, playing: false, pos: end, duration };
  await flush();
}

/** Reports that track `id` resumed playing at `positionMs`. */
export async function onResume(id: string, positionMs: number, durationMs?: number): Promise<void> {
  await onStart(id, positionMs, durationMs, true);
}

/** Reports that track `id` sought from `fromMs` to `toMs` (`END_SCRUB_BEGIN = 12` + `END_SCRUB_END = 13`). */
export async function onSeek(id: string, fromMs: number, toMs: number, durationMs?: number): Promise<void> {
  const token = userToken();
  if (!token || !reporting() || !isCatalogID(id)) {
    reported = { id: "", playing: false, pos: 0, duration: 0 };
    return;
  }
  if (reported.id !== id || !reported.playing) return;
  const duration = resolveDuration(id, durationMs || reported.duration);
  const from = whole(fromMs);
  const to = whole(toMs);
  const now = Date.now();
  enqueue({
    type: PLAY_END,
    song: id,
    at: now,
    token,
    duration,
    origin: reported.origin,
    start: reported.pos,
    end: from,
    reason: END_SCRUB_BEGIN,
  });
  enqueue({
    type: PLAY_END,
    song: id,
    at: now,
    token,
    duration,
    origin: reported.origin,
    start: from,
    end: to,
    reason: END_SCRUB_END,
  });
  reported = { ...reported, pos: to, duration };
  await flush();
}

/** Reports that track `id` ended at `positionMs` with the given reason. */
export async function onEnd(id: string, positionMs: number, reason: EndReason, durationMs?: number): Promise<void> {
  const token = userToken();
  if (!token || !reporting() || !isCatalogID(id)) {
    reported = { id: "", playing: false, pos: 0, duration: 0 };
    return;
  }
  if (reported.id !== id || !reported.playing) return;
  const duration = resolveDuration(id, durationMs || reported.duration);
  let end = whole(positionMs);
  if (reason === "natural") {
    // Natural end reports the full track length, not truncated to a whole second.
    end = duration > 0 ? duration : Math.max(0, Math.round(positionMs));
  }
  enqueue({
    type: PLAY_END,
    song: id,
    at: Date.now(),
    token,
    duration,
    origin: reported.origin,
    start: reported.pos,
    end,
    reason: END_REASON_CODES[reason],
  });
  reported = { ...reported, playing: false, pos: end, duration };
  await flush();
}
