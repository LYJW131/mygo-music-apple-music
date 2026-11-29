// Getting ready before the listener picks a song, so it starts at once.

import { warmHelper } from "./amhelper.ts";
import { UA } from "./constants.ts";
import { hasWrapper, learnAudio, wakeWrapper, wantsFairPlay, warmLossless } from "./lossless.ts";
import { resolveAAC, resolvedOrResolving } from "./playback.ts";
import { signedIn } from "./session.ts";
import type { Track } from "./types/music.ts";
import { isCatalogID, sleep } from "./util.ts";

const WARM_EVERY = 40 * 1000;
let warmed = 0;

const lossless = () => wantsFairPlay() && hasWrapper();

const PLAYING = 10 * 60 * 1000;
let playedAt = -Infinity;

/** Wakes the wrapper while the listener is about, when lossless is enabled and nothing is playing. */
export function wake(): void {
  if (lossless() && Date.now() - playedAt > PLAYING) wakeWrapper();
}

const NEXT = 12;

/**
 * Where a list of songs is played from, as MusicKit tells Apple: an album
 * (3) or a playlist (2), its IDs, and the name of where in the web player
 * it was started.
 */
export interface Origin {
  type: number;
  ids: Record<string, string>;
  feature?: string;
}

interface List {
  ids: string[];
  origin?: Origin;
}

const lists = new Map<string, List>();
const LISTED_MOST = 5000;

const runs = new Map<string, string[]>();
const RUNS_MOST = 50;
const RUN_LONGEST = 500;

export interface Run {
  key: string;
  start: boolean;
}

const playable = (tracks: Track[]) => tracks.filter((x) => !x.unavailable && isCatalogID(x.id)).map((x) => x.id);

const aside = new WeakSet<List>();

function note(all: string[], weakly = false, origin?: Origin): void {
  const list: List = { ids: all, origin };
  if (weakly) aside.add(list);
  for (const id of all) {
    const was = lists.get(id);
    if (weakly && was && !aside.has(was)) continue;
    lists.delete(id);
    lists.set(id, list);
  }
  while (lists.size > LISTED_MOST) lists.delete(lists.keys().next().value!);
}

export function shown(tracks: Track[]): void {
  note(playable(tracks), true);
}

export function listed(tracks: Track[], run?: Run, origin?: Origin): string[] {
  const ids = playable(tracks);
  if (!run) {
    note(ids, false, origin);
    return ids;
  }
  const before = run.start ? [] : (runs.get(run.key) ?? []);
  const fresh = [...new Set(ids)].filter((id) => !before.includes(id));
  const all = [...before, ...fresh].slice(-RUN_LONGEST);
  runs.delete(run.key);
  runs.set(run.key, all);
  while (runs.size > RUNS_MOST) runs.delete(runs.keys().next().value!);
  note(all);
  return fresh;
}

export const originOf = (id: string): Origin | undefined => lists.get(id)?.origin;

/** Notes that playback is active so browsing doesn't needlessly wake a remote wrapper. */
export function heard(): void {
  playedAt = Date.now();
}

/** Notes that song `id` started playing and warms audio traits for the next tracks on its page. */
export function playing(id: string): void {
  playedAt = Date.now();
  const list = lists.get(id)?.ids;
  if (!list) return;
  const at = list.indexOf(id);
  const next = list.slice(at + 1, at + 1 + NEXT);
  if (lossless()) {
    void learnAudio(next).catch(() => {});
  } else if (signedIn()) {
    enqueue(next.slice(0, FIRST));
  }
}

export function warm(): void {
  if (lossless()) warmLossless();
  if (!signedIn() || Date.now() - warmed < WARM_EVERY) return;
  warmed = Date.now();
  warmHelper();
  for (const url of [
    "https://play.music.apple.com/",
    "https://play.itunes.apple.com/",
    "https://aod-ssl.itunes.apple.com/",
  ]) {
    fetch(url, { method: "HEAD", headers: { "User-Agent": UA } })
      .then((r) => r.body?.cancel())
      .catch(() => {});
  }
}

const FIRST = 3;
const PER_MINUTE = 15;
const QUEUED_MOST = NEXT + FIRST;
let queue: string[] = [];
let running = false;
const startedAt: number[] = [];

const FOUND = 20;

export function prefetch(tracks: Track[], run?: Run, origin?: Origin): void {
  const all = listed(tracks, run, origin);
  if (!lossless() && !signedIn()) return;
  if (lossless()) {
    void learnAudio(all.slice(0, FOUND)).catch(() => {});
    return;
  }
  enqueue(all.slice(0, FIRST));
}

const STATION_ANEW = 2 * 60 * 60 * 1000;
const stationAt = new Map<string, number>();

export function stationSongs(station: string, tracks: Track[]): void {
  const start = Date.now() - (stationAt.get(station) ?? -Infinity) > STATION_ANEW;
  stationAt.delete(station);
  stationAt.set(station, Date.now());
  if (stationAt.size > RUNS_MOST) stationAt.delete(stationAt.keys().next().value!);
  const fresh = listed(tracks, { key: `station:${station}`, start });
  if (lossless()) {
    void learnAudio(fresh).catch(() => {});
    return;
  }
  if (signedIn()) enqueue(fresh.slice(0, FIRST));
}

function enqueue(songs: string[]): void {
  const ids = songs.filter((id) => !resolvedOrResolving(id));
  if (!ids.length) return;
  queue = [...ids, ...queue.filter((id) => !ids.includes(id))].slice(0, QUEUED_MOST);
  void pump();
}

async function pump(): Promise<void> {
  if (running) return;
  running = true;
  try {
    for (let id = queue.shift(); id; id = queue.shift()) {
      if (resolvedOrResolving(id)) continue;
      for (;;) {
        const now = Date.now();
        while (startedAt.length && now - startedAt[0] >= 60 * 1000) startedAt.shift();
        if (startedAt.length < PER_MINUTE) break;
        await sleep(startedAt[0] + 60 * 1000 - now);
      }
      if (resolvedOrResolving(id)) continue;
      startedAt.push(Date.now());
      if (signedIn()) await resolveAAC(id).catch(() => {});
    }
  } finally {
    running = false;
  }
}
