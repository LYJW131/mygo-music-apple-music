// Covers. Apple's catalog ones are templates the app sizes; those the
// listener uploaded (blobstore.apple.com) are registered with amhelper's
// loopback proxy so MyGo Music fetches them on demand and amhelper caches
// them on disk in host.dataDir without ever blocking playlists() or timing out.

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

let coverBaseURL = "";
const registered = new Set<string>();

function blobstoreItem(artwork: Artwork | undefined): { name: string; url: string } | null {
  const url = artwork?.url;
  if (!url || !/^https:\/\/[^/]+\.blobstore\.apple\.com\//.test(url)) return null;
  const name = coverName(url);
  return name ? { name, url } : null;
}

/**
 * Registers uncached blobstore covers with amhelper's local HTTP proxy in one
 * instant RPC so keptArt() immediately returns a working loopback URL instead
 * of waiting on network downloads or returning undefined.
 */
export async function ensureCovers(artworks: (Artwork | undefined)[], _timeoutMs?: number): Promise<void> {
  if (helperMissing()) return;
  const kept = host.storage.get<Record<string, number>>("covers") ?? {};
  const items: { name: string; url: string }[] = [];
  const seen = new Set<string>();
  for (const artwork of artworks) {
    const item = blobstoreItem(artwork);
    if (!item || kept[item.name] || seen.has(item.name)) continue;
    if (coverBaseURL && registered.has(item.name)) continue;
    seen.add(item.name);
    items.push({ name: coverFileName(item.name), url: item.url });
  }
  if (!items.length) return;
  try {
    const res = await rpc<{ baseUrl?: string }>("coverRegister", { items }, 10_000);
    if (res?.baseUrl) {
      coverBaseURL = res.baseUrl;
      for (const name of seen) registered.add(name);
    }
  } catch {
    // Platform without amhelper or transient startup failure; keptArt falls back cleanly.
  }
}

/** A cover of the library, which may be the listener's own. */
export function keptArt(artwork: Artwork | undefined): string | undefined {
  const url = artwork?.url;
  if (!url || !/^https:\/\/[^/]+\.blobstore\.apple\.com\//.test(url)) return art(artwork);
  const name = coverName(url);
  if (!name) return undefined;
  const kept = host.storage.get<Record<string, number>>("covers") ?? {};
  if (kept[name]) return fileURL(coverPath(name));
  if (coverBaseURL) {
    if (!registered.has(name)) {
      registered.add(name);
      void rpc("coverRegister", { items: [{ name: coverFileName(name), url }] }, 10_000).catch(() => {
        registered.delete(name);
      });
    }
    return `${coverBaseURL}${coverFileName(name)}`;
  }
  void ensureCovers([artwork]);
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
