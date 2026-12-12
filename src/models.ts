// Maps structured amhelper (amcore-hiro-go) DTOs into MyGo Music shapes.

import { art, keptArt } from "./artwork.ts";
import type { AmpAlbumDTO, AmpArtistDTO, AmpPlaylistDTO, AmpStationDTO, AmpTrackDTO } from "./types/apple.ts";
import type { Album, Artist, Playlist, Station, Track } from "./types/music.ts";
import { isCatalogID } from "./util.ts";

// An artist without an ID, by name: the artist page looks them up.
const byName = (name: string): Artist => ({ id: `name:${name}`, name });

/**
 * The artist of a catalog song or album that doesn't say their ID, as the
 * library's songs mostly don't: the artist page asks the catalog for that
 * song's or album's artists, which a search by name gets wrong for artists
 * whose names differ only in case, as LiSA and LISA.
 */
export function artistOf(type: "songs" | "albums", id: string, name: string): Artist {
  return isCatalogID(id) ? { id: `of:${type}:${id}:${name}`, name } : byName(name);
}

/** What an artistOf ID says: whose artist, and their name. */
export function artistOfParts(id: string): { type: string; of: string; name: string } | null {
  const m = id.match(/^of:(songs|albums):(\d+):([\s\S]*)$/);
  return m ? { type: m[1], of: m[2], name: m[3] } : null;
}

export function trackFromDTO(item: AmpTrackDTO): Track {
  const id = item.id;
  const artistName = item.artistName ?? "";
  const artists = [{ id: item.artistId || artistOf("songs", id, artistName).id, name: artistName }];
  const albumId = item.albumId ?? "";
  const artwork = item.artworkUrl ? { url: item.artworkUrl } : undefined;
  return {
    id,
    name: item.name ?? "",
    artists,
    album: {
      id: albumId,
      name: item.albumName ?? "",
      imageUrl: keptArt(artwork),
      artists: item.albumArtistName ? [artistOf("albums", albumId, item.albumArtistName)] : artists,
    },
    duration: item.duration ?? 0,
    url: item.url,
    unavailable: !!item.unavailable,
  };
}

export const tracksFromDTO = (items: AmpTrackDTO[] | undefined): Track[] => (items ?? []).map(trackFromDTO);

export function albumFromDTO(item: AmpAlbumDTO): Album {
  const id = item.id;
  const artwork = item.artworkUrl ? { url: item.artworkUrl } : undefined;
  return {
    id,
    name: item.name ?? "",
    imageUrl: keptArt(artwork),
    artists: item.artistName
      ? [{ id: item.artistId || artistOf("albums", id, item.artistName).id, name: item.artistName }]
      : [],
    released: item.released,
    ...(item.saved !== undefined ? { saved: item.saved } : {}),
  };
}

export function artistFromDTO(item: AmpArtistDTO): Artist {
  const artwork = item.artworkUrl ? { url: item.artworkUrl } : undefined;
  return { id: item.id, name: item.name ?? "", imageUrl: art(artwork) };
}

export function playlistFromDTO(item: AmpPlaylistDTO): Playlist {
  const library = item.id.startsWith("p.");
  const artwork = item.artworkUrl ? { url: item.artworkUrl } : undefined;
  return {
    id: item.id,
    name: item.name ?? "",
    imageUrl: library ? keptArt(artwork) : art(artwork),
    description: item.description ?? "",
    owner: item.owner ?? "",
    trackCount: item.trackCount || undefined,
    mine: !!item.mine,
    saved: !!item.saved,
    ...(item.tracks ? { tracks: tracksFromDTO(item.tracks) } : {}),
  };
}

export function stationFromDTO(item: AmpStationDTO): Station {
  const artwork = item.artworkUrl ? { url: item.artworkUrl } : undefined;
  return {
    id: item.id,
    name: item.name ?? "",
    imageUrl: art(artwork),
    description: item.description ?? "",
  };
}
