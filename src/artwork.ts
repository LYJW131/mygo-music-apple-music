// Covers. Apple's catalog ones are templates the app sizes; those the
// listener uploaded are fetched through amhelper and cached in host.dataDir.

import { helperMissing, rpc } from "./amhelper.ts";
import type { Artwork } from "./types/apple.ts";

/** A catalog cover, as the template the app fills in: {size} for both sides. */
export function art(artwork: Artwork | undefined): string | undefined {
  if (!artwork?.url) return undefined;
  return artwork.url
    .replace("{w}x{h}", "{size}x{size}")
    .replace("{w}", "{size}")
    .replace("{h}", "{size}")
    .replace("{c}", "cc") // a crop, as profile pictures take
    .replace("{f}", "jpg");
}

const COVERS_KEPT = 500;
const COVER_FETCHES = 8;
const queue: { name: string; url: string; done: (ok: boolean) => void }[] = [];
const inflight = new Map<string, Promise<boolean>>();
let fetching = 0;

function blobstoreItem(artwork: Artwork | undefined): { name: string; url: string } | null {
  const url = artwork?.url;
  if (!url || !/^https:\/\/[^/]+\.blobstore\.apple\.com\//.test(url)) return null;
  const name = coverName(url);
  return name ? { name, url } : null;
}

function scheduleCover(name: string, url: string): Promise<boolean> {
  const existing = inflight.get(name);
  if (existing) return existing;
  const p = new Promise<boolean>((resolve) => {
    queue.push({ name, url, done: resolve });
    for (let i = 0; i < COVER_FETCHES; i++) void keepCovers();
  }).finally(() => {
    inflight.delete(name);
  });
  inflight.set(name, p);
  return p;
}

/**
 * Fetches any uncached blobstore covers before returning, bounded by timeoutMs
 * so the first render of playlists and library pages has covers ready instead
 * of returning undefined until the next refresh.
 */
export async function ensureCovers(artworks: (Artwork | undefined)[], timeoutMs = 8000): Promise<void> {
  if (helperMissing()) return;
  const kept = host.storage.get<Record<string, number>>("covers") ?? {};
  const pending: Promise<boolean>[] = [];
  const seen = new Set<string>();
  for (const artwork of artworks) {
    const item = blobstoreItem(artwork);
    if (!item || kept[item.name] || seen.has(item.name)) continue;
    seen.add(item.name);
    pending.push(scheduleCover(item.name, item.url));
  }
  if (!pending.length) return;
  if (timeoutMs <= 0) {
    await Promise.allSettled(pending);
    return;
  }
  let timer: ReturnType<typeof setTimeout> | undefined;
  await Promise.race([
    Promise.allSettled(pending),
    new Promise<void>((resolve) => {
      timer = setTimeout(resolve, timeoutMs);
    }),
  ]);
  if (timer) clearTimeout(timer);
}

/** A cover of the library, which may be the listener's own. */
export function keptArt(artwork: Artwork | undefined): string | undefined {
  const url = artwork?.url;
  if (!url || !/^https:\/\/[^/]+\.blobstore\.apple\.com\//.test(url)) return art(artwork);
  const name = coverName(url);
  if (!name) return undefined;
  const kept = host.storage.get<Record<string, number>>("covers") ?? {};
  if (kept[name]) return fileURL(coverPath(name));
  void scheduleCover(name, url);
  return undefined;
}

/**
 * The blobstore object's own name, which stays as long as the picture does;
 * the signature around it changes every day.
 */
export function coverName(url: string): string {
  const m = url.match(/\/([0-9a-f]{8}-[0-9a-f-]{27})\/image\b/i);
  return m ? m[1].toLowerCase() : "";
}

const coverFileName = (name: string): string => `cover-${name}.jpg`;
const coverPath = (name: string): string => `${host.dataDir}/${coverFileName(name)}`;

export function fileURL(path: string): string {
  path = path.replace(/\\/g, "/");
  return "file://" + (path.startsWith("/") ? "" : "/") + encodeURI(path);
}

async function keepOne(name: string, url: string): Promise<boolean> {
  if (helperMissing()) return false;
  try {
    const res = await rpc<{ url?: string }>("cover", { name: coverFileName(name), url }, 180_000);
    return !!res?.url;
  } catch {
    return false;
  }
}

async function keepCovers(): Promise<void> {
  if (fetching >= COVER_FETCHES || !queue.length) return;
  fetching++;
  try {
    for (let next = queue.shift(); next; next = queue.shift()) {
      const { name, url, done } = next;
      let ok = false;
      try {
        ok = await keepOne(name, url);
        if (ok) {
          const kept = host.storage.get<Record<string, number>>("covers") ?? {};
          kept[name] = Date.now();
          const names = Object.keys(kept);
          if (names.length > COVERS_KEPT) {
            names.sort((a, b) => kept[a] - kept[b]);
            for (const old of names.slice(0, names.length - COVERS_KEPT)) delete kept[old];
          }
          host.storage.set("covers", kept);
        }
      } finally {
        done(ok);
      }
    }
  } finally {
    fetching--;
  }
}
