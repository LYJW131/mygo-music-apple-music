// Synced lyrics fetched and parsed natively by amhelper (amcore-hiro-go/lyrics).

import { ampCall } from "./api.ts";
import { signedIn } from "./session.ts";
import type { LyricLine, Lyrics } from "./types/music.ts";
import { isCatalogID } from "./util.ts";

const lyricsLanguage = (): string => (host.language() === "zh-CN" ? "zh-Hans-CN" : "en-US");

export async function lyrics({ id }: { id: string }): Promise<Lyrics | null> {
  if (!isCatalogID(id) || !signedIn()) return null;
  const res = await ampCall<{ lines?: LyricLine[] }>(
    "ampLyrics",
    { id, language: lyricsLanguage(), script: "en-Latn" },
    { requireAuth: true },
  ).catch(() => null);
  return res?.lines?.length ? { lines: res.lines } : null;
}
