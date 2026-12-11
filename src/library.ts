// The listener's library, ratings, and playlist CRUD backed by amhelper's
// amcore-hiro-go/ampapi/library RPCs, with lightweight client-side cache and
// optimistic playlist edit read-back while Apple catches up.

import { allPages, ampCall } from "./api.ts";
import { ensureCovers } from "./artwork.ts";
import { forget, forgetAll, kept } from "./background.ts";
import { albumFromDTO, playlistFromDTO, tracksFromDTO } from "./models.ts";
import { prefetch, shown } from "./prefetch.ts";
import { signedIn } from "./session.ts";
import type { AmpAlbumDTO, AmpPlaylistDTO, AmpTrackDTO } from "./types/apple.ts";
import type { Album, Playlist, Track } from "./types/music.ts";
import { fail, isCatalogID, isLibrarySong } from "./util.ts";

/** How long what can't tell when it changed is kept: favorites, albums, stations. */
export const LIST_KEPT = 10 * 60 * 1000;

const changed = new Map<string, string>();
const catalogIDs = new Map<string, string>();
const loadedTracks = new Map<string, Track[]>();
let favoritesID: string | null | undefined;

/** Forgets what was kept of the listener, who signed out or in. */
export function forgetLibrary(): void {
  forgetAll();
  changed.clear();
  catalogIDs.clear();
  loadedTracks.clear();
  edits.clear();
  favoritesID = undefined;
}

/** Notes the latest tracks loaded for library playlist id for optimistic edits. */
export function noteLoadedPlaylistTracks(id: string, tracks: Track[]): void {
  loadedTracks.set(id, tracks);
}

/** The listener's playlists, Favorite Songs among them, from amhelper. */
export function libraryPlaylists(ahead = false): Promise<AmpPlaylistDTO[]> {
  return kept(
    "playlists",
    { maxAge: ahead ? 60 * 1000 : 0 },
    async (pause, urgent) => {
      const lists = await allPages<AmpPlaylistDTO>(
        async (offset, limit) => {
          const res = await ampCall<{ playlists?: AmpPlaylistDTO[]; total?: number; more?: boolean }>(
            "ampLibraryPlaylists",
            { offset, limit },
            { requireAuth: true },
          );
          return { items: res?.playlists ?? [], total: res?.total, more: res?.more };
        },
        { limit: 100, max: 500, pause, urgent },
      );
      changed.clear();
      favoritesID = null;
      for (const p of lists) {
        if (p.lastModifiedDate) changed.set(p.id, p.lastModifiedDate);
        if (p.catalogId) catalogIDs.set(p.id, p.catalogId);
        if (p.isFavorites || (p.canDelete === false && !p.hasCatalog && !p.catalogId)) favoritesID = p.id;
      }
      return lists;
    },
    ahead,
  );
}

/** A library playlist's catalog ID, if it has one and the list of them said so. */
export const playlistCatalogID = (id: string): string | undefined => catalogIDs.get(id);

/** How a library playlist fetched before stays good: as long as it hasn't changed. */
export function playlistFreshness(id: string) {
  const version = changed.get(id);
  return version ? { version, maxAge: Infinity } : { maxAge: LIST_KEPT };
}

/** The listener's playlists by when they last changed, the latest first, but Favorite Songs. */
export const recentlyChanged = (): string[] =>
  [...changed.entries()]
    .filter(([id]) => id !== favoritesID)
    .sort((a, b) => b[1].localeCompare(a[1]))
    .map(([id]) => id);

export async function recentTracks(): Promise<Track[]> {
  const res = await ampCall<{ tracks?: AmpTrackDTO[] }>("ampRecentPlayedTracks", { limit: 50 }, { requireAuth: true });
  return tracksFromDTO(res?.tracks);
}

export const recent = (): Promise<Track[]> =>
  recentTracks().then((tracks) => {
    shown(tracks);
    return tracks;
  });

export async function liked(
  { offset = 0 }: { offset?: number },
  ahead = false,
): Promise<{ tracks: Track[]; more: boolean }> {
  if (favoritesID === undefined) await libraryPlaylists(ahead);
  const favorites = favoritesID;
  const version = favorites ? changed.get(favorites) : undefined;
  return kept(
    `liked:${offset}`,
    { version, maxAge: LIST_KEPT },
    async () => {
      const res = await ampCall<{ tracks?: AmpTrackDTO[]; more?: boolean }>(
        "ampLibrarySongs",
        { ...(favorites ? { playlistId: favorites } : {}), offset, limit: 100 },
        { requireAuth: true },
      );
      return { tracks: tracksFromDTO(res?.tracks), more: !!res?.more };
    },
    ahead,
  ).then((page) => {
    if (!ahead) prefetch(page.tracks);
    return page;
  });
}

export async function isLiked({ ids }: { ids: string[] }): Promise<Record<string, boolean>> {
  const out: Record<string, boolean> = Object.fromEntries(ids.map((id) => [id, false]));
  const queryIds = ids.filter((id) => isCatalogID(id) || isLibrarySong(id));
  if (!signedIn() || !queryIds.length) return out;
  const res = await ampCall<{ ratings?: Record<string, number> }>(
    "ampSongRatings",
    { ids: queryIds },
    { requireAuth: true },
  );
  for (const [id, val] of Object.entries(res?.ratings ?? {})) {
    out[id] = val === 1;
  }
  return out;
}

export async function like({ id, on }: { id: string; on: boolean }): Promise<void> {
  if (!isCatalogID(id)) throw fail("unsupported");
  if (on) {
    await ampCall("ampSetSongRating", { id, value: 1, addToLibrary: true }, { requireAuth: true });
    forget("recentlyAdded");
  } else {
    await ampCall("ampRemoveSongRating", { id }, { requireAuth: true });
  }
  forget("liked:");
  if (favoritesID) forget(`playlist:${favoritesID}`);
}

export function savedAlbums(
  { offset = 0 }: { offset?: number },
  ahead = false,
): Promise<{ albums: Album[]; more: boolean }> {
  return kept(
    `albums:${offset}`,
    { maxAge: LIST_KEPT },
    async () => {
      const res = await ampCall<{ albums?: AmpAlbumDTO[]; more?: boolean }>(
        "ampLibraryAlbums",
        { offset, limit: 100 },
        { requireAuth: true },
      );
      const items = res?.albums ?? [];
      await ensureCovers(items.map((a) => (a.artworkUrl ? { url: a.artworkUrl } : undefined)));
      return { albums: items.map(albumFromDTO), more: !!res?.more };
    },
    ahead,
  );
}

export async function saveAlbum({ id, on }: { id: string; on: boolean }): Promise<void> {
  forget("albums:");
  forget("recentlyAdded");
  if (on) {
    await ampCall("ampAddToLibrary", { kind: "albums", id }, { requireAuth: true });
    return;
  }
  await ampCall("ampRemoveLibraryAlbum", { id }, { requireAuth: true });
}

export async function savePlaylist({ id, on }: { id: string; on: boolean }): Promise<void> {
  forget("recentlyAdded");
  if (on) {
    await ampCall("ampAddToLibrary", { kind: "playlists", id }, { requireAuth: true });
    return;
  }
  await ampCall("ampRemoveLibraryPlaylist", { id }, { requireAuth: true });
}

/** The sidebar's playlists: Favorite Songs is the app's own Liked page. */
export async function playlists(): Promise<Playlist[]> {
  const lists = await libraryPlaylists();
  const shownLists = lists.filter((p) => p.id !== favoritesID);
  await ensureCovers(shownLists.map((p) => (p.artworkUrl ? { url: p.artworkUrl } : undefined)));
  return shownLists.map((p) => asEdited(playlistFromDTO(p))).filter((p): p is Playlist => !!p);
}

export async function createPlaylist({ name }: { name: string }): Promise<Playlist> {
  const res = await ampCall<{ playlist?: AmpPlaylistDTO }>("ampCreatePlaylist", { name }, { requireAuth: true });
  if (!res?.playlist) throw new Error("Apple Music didn't make the playlist");
  return { ...playlistFromDTO(res.playlist), mine: true, tracks: [] };
}

export async function addToPlaylist({ id, trackIds }: { id: string; trackIds: string[] }): Promise<void> {
  const valid = trackIds.filter((song) => isCatalogID(song) || isLibrarySong(song));
  if (!valid.length) return;
  await ampCall("ampAddToPlaylist", { id, trackIds: valid }, { requireAuth: true });
  const e = edits.get(id);
  if (e) e.tracks = undefined;
  loadedTracks.delete(id);
  forget(`playlist:${id}`);
}

const EDIT_SETTLES = 5 * 60 * 1000;

interface Edit {
  at: number;
  name?: string;
  deleted?: boolean;
  tracks?: Track[];
}

const edits = new Map<string, Edit>();

/** What the listener lately changed of playlist id. */
export function edited(id: string): Edit | undefined {
  const e = edits.get(id);
  if (e && Date.now() - e.at > EDIT_SETTLES) {
    edits.delete(id);
    return undefined;
  }
  return e;
}

function noteEdit(id: string, change: (e: Edit) => void): void {
  const e = edited(id) ?? { at: 0 };
  change(e);
  e.at = Date.now();
  edits.set(id, e);
  forget(`playlist:${id}`);
}

/** pl as the listener last changed it, or null for one they deleted. */
export function asEdited(pl: Playlist): Playlist | null {
  const e = edited(pl.id);
  if (e?.deleted) return null;
  return e?.name ? { ...pl, name: e.name } : pl;
}

export async function renamePlaylist({ id, name }: { id: string; name: string }): Promise<void> {
  await ampCall("ampRenamePlaylist", { id, name }, { requireAuth: true });
  noteEdit(id, (e) => (e.name = name));
}

export async function deletePlaylist({ id }: { id: string }): Promise<void> {
  await ampCall("ampDeletePlaylist", { id }, { requireAuth: true });
  noteEdit(id, (e) => (e.deleted = true));
  loadedTracks.delete(id);
  forget("recentlyAdded");
}

export async function removeFromPlaylist({ id, trackIds }: { id: string; trackIds: string[] }): Promise<void> {
  try {
    await ampCall("ampRemoveFromPlaylist", { id, trackIds }, { requireAuth: true });
  } catch (err) {
    forget(`playlist:${id}`);
    throw err;
  }
  const base = edited(id)?.tracks ?? loadedTracks.get(id);
  if (base) {
    const out = new Set(trackIds);
    noteEdit(id, (e) => (e.tracks = base.filter((tr) => !out.has(tr.id))));
  } else {
    forget(`playlist:${id}`);
  }
}

export async function movePlaylistTrack({ id, from, to }: { id: string; from: number; to: number }): Promise<void> {
  try {
    await ampCall("ampReorderPlaylist", { id, from, to }, { requireAuth: true });
  } catch (err) {
    forget(`playlist:${id}`);
    throw err;
  }
  const base = edited(id)?.tracks ?? loadedTracks.get(id);
  if (base && from >= 0 && to >= 0 && from < base.length && to < base.length) {
    const next = [...base];
    const [moving] = next.splice(from, 1);
    next.splice(to, 0, moving);
    noteEdit(id, (e) => (e.tracks = next));
  } else {
    forget(`playlist:${id}`);
  }
}
