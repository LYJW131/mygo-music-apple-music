// Albums, artists and playlists, fetched via amhelper's amcore-hiro-go RPCs.

import { ampCall } from "./api.ts";
import { ensureCovers } from "./artwork.ts";
import { kept } from "./background.ts";
import { edited, noteLoadedPlaylistTracks, playlistCatalogID, playlistFreshness } from "./library.ts";
import { albumFromDTO, artistFromDTO, playlistFromDTO, tracksFromDTO } from "./models.ts";
import { prefetch, warm } from "./prefetch.ts";
import type { AmpAlbumDTO, AmpArtistDTO, AmpPlaylistDTO, AmpTrackDTO } from "./types/apple.ts";
import type { AlbumPage, ArtistPage, Playlist } from "./types/music.ts";
import { fail, t } from "./util.ts";

// MusicKit's container types, which plays from these pages are reported with.
const PLAYLIST = 2;
const ALBUM = 3;

export async function album({ id }: { id: string }): Promise<AlbumPage> {
  warm();
  const isLibrary = id.startsWith("l.");
  const res = await ampCall<{ album?: AmpAlbumDTO; tracks?: AmpTrackDTO[] }>(
    "ampAlbum",
    { id },
    { requireAuth: isLibrary },
  );
  if (!res?.album) throw fail("unavailable", t("Apple Music doesn't have this"));
  const songs = tracksFromDTO(res.tracks);
  if (isLibrary) {
    prefetch(songs, undefined, { type: ALBUM, ids: { "cloud-album-id": id } });
    return { album: { ...albumFromDTO(res.album), id, saved: true }, tracks: songs };
  }
  prefetch(songs, undefined, { type: ALBUM, ids: { "album-adam-id": id }, feature: "new / album_detail" });
  return { album: albumFromDTO(res.album), tracks: songs };
}

export async function artist({ id }: { id: string }): Promise<ArtistPage> {
  warm();
  const res = await ampCall<{ artist?: AmpArtistDTO; tracks?: AmpTrackDTO[]; albums?: AmpAlbumDTO[] }>("ampArtist", {
    id,
  });
  if (!res?.artist) throw fail("unavailable", t("Apple Music doesn't have this"));
  const top = tracksFromDTO(res.tracks);
  const albums = (res.albums ?? []).map(albumFromDTO);
  prefetch(top);
  return { artist: artistFromDTO(res.artist), tracks: top, albums };
}

/** One of the listener's playlists, kept until it changes. */
export function libraryPlaylist(id: string, ahead = false): Promise<Playlist> {
  return kept(
    `playlist:${id}`,
    playlistFreshness(id),
    async () => {
      const res = await ampCall<{ playlist?: AmpPlaylistDTO }>("ampPlaylist", { id }, { requireAuth: true });
      if (!res?.playlist) throw fail("unavailable", t("Apple Music doesn't have this"));
      await ensureCovers(
        [res.playlist.artworkUrl ? { url: res.playlist.artworkUrl } : undefined],
        ahead ? 10_000 : 8000,
      );
      const pl = playlistFromDTO(res.playlist);
      const tracks = pl.tracks ?? [];
      noteLoadedPlaylistTracks(pl.id, tracks);
      return { ...pl, trackCount: tracks.length, tracks };
    },
    ahead,
  );
}

export async function playlist({ id }: { id: string }): Promise<Playlist> {
  warm();
  if (id.startsWith("p.")) {
    let found = await libraryPlaylist(id);
    const e = edited(id);
    if (e?.deleted) throw fail("unavailable", t("Apple Music doesn't have this"));
    if (e?.name) found = { ...found, name: e.name };
    if (e?.tracks) {
      found = { ...found, tracks: e.tracks, trackCount: e.tracks.length };
    }
    const global = playlistCatalogID(id);
    prefetch(found.tracks ?? [], undefined, {
      type: PLAYLIST,
      ids: global ? { "global-playlist-id": global, "universal-library-id": id } : { "universal-library-id": id },
    });
    return found;
  }
  const res = await ampCall<{ playlist?: AmpPlaylistDTO }>("ampPlaylist", { id });
  if (!res?.playlist) throw fail("unavailable", t("Apple Music doesn't have this"));
  const dto = res.playlist;
  const pl = playlistFromDTO(dto);
  const tracks = pl.tracks ?? [];
  if (pl.id.startsWith("p.")) {
    noteLoadedPlaylistTracks(pl.id, tracks);
    const e = edited(pl.id);
    if (e?.deleted) throw fail("unavailable", t("Apple Music doesn't have this"));
    let out: Playlist = { ...pl, trackCount: tracks.length, tracks };
    if (e?.name) out = { ...out, name: e.name };
    if (e?.tracks) out = { ...out, tracks: e.tracks, trackCount: e.tracks.length };
    const global = playlistCatalogID(pl.id) ?? id;
    prefetch(out.tracks ?? [], undefined, {
      type: PLAYLIST,
      ids: { "global-playlist-id": global, "universal-library-id": pl.id },
    });
    return out;
  }
  const version = dto.versionHash;
  prefetch(tracks, undefined, {
    type: PLAYLIST,
    ids: version ? { "global-playlist-id": id, "playlist-version-hash": version } : { "global-playlist-id": id },
    feature: "new / playlist_detail",
  });
  return { ...pl, trackCount: tracks.length, tracks };
}
