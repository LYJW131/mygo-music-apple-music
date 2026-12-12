// Structured DTOs returned by amhelper's amcore-hiro-go AMP API RPCs.

export interface Artwork {
  url?: string;
  width?: number;
  height?: number;
}

export interface AmpTrackDTO {
  id: string;
  libraryId?: string;
  name: string;
  artistName: string;
  artistId?: string;
  albumId?: string;
  albumName: string;
  albumArtistName?: string;
  artworkUrl?: string;
  duration: number;
  url?: string;
  unavailable?: boolean;
  uploaded?: boolean;
}

export interface AmpAlbumDTO {
  id: string;
  libraryId?: string;
  catalogId?: string;
  name: string;
  artistName?: string;
  artistId?: string;
  artworkUrl?: string;
  released?: string;
  saved?: boolean;
  trackCount?: number;
}

export interface AmpArtistDTO {
  id: string;
  name: string;
  artworkUrl?: string;
}

export interface AmpPlaylistDTO {
  id: string;
  catalogId?: string;
  versionHash?: string;
  name: string;
  artworkUrl?: string;
  description?: string;
  owner?: string;
  trackCount?: number;
  mine?: boolean;
  saved?: boolean;
  canEdit?: boolean;
  canDelete?: boolean;
  hasCatalog?: boolean;
  isFavorites?: boolean;
  lastModifiedDate?: string;
  tracks?: AmpTrackDTO[];
}

export interface AmpStationDTO {
  id: string;
  name: string;
  description?: string;
  artworkUrl?: string;
  isLive?: boolean;
}

export interface AmpSectionDTO {
  id?: string;
  title: string;
  style?: string;
  tracks?: AmpTrackDTO[];
  albums?: AmpAlbumDTO[];
  artists?: AmpArtistDTO[];
  playlists?: AmpPlaylistDTO[];
  stations?: AmpStationDTO[];
  moreUrl?: string;
}

export interface AmpParsedURLDTO {
  matched: boolean;
  raw?: string;
  storefront?: string;
  type?: "song" | "album" | "playlist" | "artist" | "station" | "music-video";
  id?: string;
  trackId?: string;
}

export interface AmpProfileDTO {
  id?: string;
  socialId?: string;
  name?: string;
  handle?: string;
  avatarUrl?: string;
  subscriptionActive?: boolean;
}

export interface AmpStorefrontDTO {
  id: string;
  defaultLanguageTag?: string;
}

export interface AmpSearchResultDTO {
  term: string;
  tracks?: AmpTrackDTO[];
  albums?: AmpAlbumDTO[];
  artists?: AmpArtistDTO[];
  playlists?: AmpPlaylistDTO[];
  more?: boolean;
}

export interface AmpBrowseHomeDTO {
  storefront?: string;
  charts?: AmpSectionDTO[];
  recommendations?: AmpSectionDTO[];
  recent?: AmpTrackDTO[];
}
