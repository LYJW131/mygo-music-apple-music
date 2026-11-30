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
const queue: { name: string; url: string }[] = [];
let fetching = 0;

/** A cover of the library, which may be the listener's own. */
export function keptArt(artwork: Artwork | undefined): string | undefined {
  const url = artwork?.url;
  if (!url || !/^https:\/\/[^/]+\.blobstore\.apple\.com\//.test(url)) return art(artwork);
  const name = coverName(url);
  if (!name) return undefined;
  const kept = host.storage.get<Record<string, number>>("covers") ?? {};
  if (kept[name]) return fileURL(coverPath(name));
  if (!queue.some((c) => c.name === name)) queue.push({ name, url });
  for (let i = 0; i < COVER_FETCHES; i++) void keepCovers();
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
const coverPath = (name: string): string => `${host.dataDir}/covers/${coverFileName(name)}`;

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
      const { name, url } = next;
      if (!(await keepOne(name, url))) continue;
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
    fetching--;
  }
}
