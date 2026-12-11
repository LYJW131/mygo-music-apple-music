// Search, suggestions, and music.apple.com links delegated to amhelper RPCs.

import { ampCall } from "./api.ts";
import { albumFromDTO, artistFromDTO, playlistFromDTO, trackFromDTO, tracksFromDTO } from "./models.ts";
import { album, artist, playlist } from "./pages.ts";
import { listed, prefetch, warm } from "./prefetch.ts";
import type { AmpParsedURLDTO, AmpSearchResultDTO, AmpTrackDTO } from "./types/apple.ts";
import type { SearchKind, SearchResult, Track } from "./types/music.ts";

export async function search({
  query: term,
  kind,
  offset = 0,
}: {
  query: string;
  kind: SearchKind;
  offset?: number;
}): Promise<SearchResult> {
  warm();
  if (!["tracks", "albums", "artists", "playlists"].includes(kind)) {
    return { [kind]: [], more: false };
  }
  if (offset === 0 && term.includes("music.apple.com")) {
    const parsed = await ampCall<AmpParsedURLDTO>("ampParseURL", { url: term, mode: "album" }).catch(() => null);
    if (parsed?.matched && parsed.id) {
      const found = await fromLink(parsed, kind).catch(() => null);
      if (found) return found;
    }
  }
  const res = await ampCall<AmpSearchResultDTO>("ampSearch", { term, kind, limit: 25, offset });
  let found: SearchResult[SearchKind];
  switch (kind) {
    case "tracks":
      found = tracksFromDTO(res?.tracks);
      break;
    case "albums":
      found = (res?.albums ?? []).map(albumFromDTO);
      break;
    case "artists":
      found = (res?.artists ?? []).map(artistFromDTO);
      break;
    case "playlists":
      found = (res?.playlists ?? []).map(playlistFromDTO);
      break;
  }
  if (kind === "tracks") {
    const run = { key: `search:${term}`, start: !offset };
    if (offset) listed(found as Track[], run);
    else prefetch(found as Track[], run);
  }
  return { [kind]: found, more: !!res?.more };
}

async function fromLink(link: AmpParsedURLDTO, kind: SearchKind): Promise<SearchResult | null> {
  if (link.type === "song" || link.trackId) {
    if (kind !== "tracks") return null;
    const songId = link.trackId || link.id;
    if (!songId) return null;
    const res = await ampCall<{ track?: AmpTrackDTO }>("ampTrack", { id: songId });
    return res?.track ? { tracks: [trackFromDTO(res.track)], more: false } : null;
  }
  if (!link.id) return null;
  if (link.type === "album" && kind === "albums") {
    const page = await album({ id: link.id });
    return { albums: [page.album], more: false };
  }
  if (link.type === "album" && kind === "tracks") {
    const page = await album({ id: link.id });
    return { tracks: page.tracks, more: false };
  }
  if (link.type === "playlist" && kind === "playlists") {
    const pl = await playlist({ id: link.id });
    return { playlists: [pl], more: false };
  }
  if (link.type === "artist" && kind === "artists") {
    const page = await artist({ id: link.id });
    return { artists: [page.artist], more: false };
  }
  return null;
}

export async function suggest({ query: term }: { query: string }): Promise<string[]> {
  warm();
  if (!term?.trim()) return [];
  const res = await ampCall<{ suggestions?: string[] }>("ampSuggest", { term, limit: 10 });
  return (res?.suggestions ?? []).filter(Boolean);
}
