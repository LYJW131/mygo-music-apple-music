// Home, and the plugin's own pages: charts and recently added, powered by amhelper RPCs.

import { allPages, ampCall, storefront } from "./api.ts";
import { ensureCovers } from "./artwork.ts";
import { kept } from "./background.ts";
import { LIST_KEPT } from "./library.ts";
import { albumFromDTO, playlistFromDTO, stationFromDTO, tracksFromDTO } from "./models.ts";
import { listed, shown, warm } from "./prefetch.ts";
import type { AmpAlbumDTO, AmpBrowseHomeDTO, AmpPlaylistDTO, AmpSectionDTO } from "./types/apple.ts";
import type { Browse, Section } from "./types/music.ts";
import { fail, t } from "./util.ts";

function chartSection(
  list: AmpSectionDTO[] | undefined,
  kind: "tracks" | "albums" | "playlists",
): AmpSectionDTO | undefined {
  return (list ?? []).find((s) => (s[kind]?.length ?? 0) > 0);
}

export async function home(): Promise<Browse> {
  warm();
  const data = await ampCall<AmpBrowseHomeDTO>("ampBrowseHome", { chartLimit: 30, recentLimit: 30 });
  const sections: Section[] = [];

  const topSongs = chartSection(data?.charts, "tracks");
  if (topSongs?.tracks?.length) {
    sections.push({
      title: topSongs.title || t("Top Songs"),
      tracks: tracksFromDTO(topSongs.tracks),
      morePage: "charts",
    });
  }
  const recent = tracksFromDTO(data?.recent);
  if (recent.length) sections.push({ title: t("Recently Played"), tracks: recent.slice(0, 30) });

  for (const s of sections) shown(s.tracks ?? []);

  for (const rec of data?.recommendations ?? []) {
    const albums = (rec.albums ?? []).map(albumFromDTO);
    const playlists = (rec.playlists ?? []).map(playlistFromDTO);
    const stations = (rec.stations ?? []).filter((s) => !s.isLive).map(stationFromDTO);
    if (!albums.length && !playlists.length && !stations.length) continue;
    const section: Section = { title: rec.title || "" };
    if (albums.length) section.albums = albums;
    if (playlists.length) section.playlists = playlists;
    if (stations.length) section.stations = stations;
    sections.push(section);
  }

  const topAlbums = chartSection(data?.charts, "albums");
  if (topAlbums?.albums?.length) {
    sections.push({
      title: topAlbums.title || t("Top Albums"),
      albums: topAlbums.albums.map(albumFromDTO),
      morePage: "charts",
    });
  }
  const topPlaylists = chartSection(data?.charts, "playlists");
  if (topPlaylists?.playlists?.length) {
    sections.push({
      title: topPlaylists.title || t("Top Playlists"),
      playlists: topPlaylists.playlists.map(playlistFromDTO),
    });
  }
  return { title: "Apple Music", sections };
}

export async function browse({ page }: { page: string }): Promise<Browse> {
  warm();
  if (page === "charts") {
    const res = await ampCall<{ storefront?: string; sections?: AmpSectionDTO[] }>("ampCharts", { limit: 100 });
    const sections: Section[] = [];
    const topSongs = chartSection(res?.sections, "tracks");
    if (topSongs?.tracks?.length) {
      const songs = tracksFromDTO(topSongs.tracks);
      listed(songs);
      sections.push({ title: topSongs.title || t("Top Songs"), tracks: songs });
    }
    const topAlbums = chartSection(res?.sections, "albums");
    if (topAlbums?.albums?.length) {
      sections.push({ title: topAlbums.title || t("Top Albums"), albums: topAlbums.albums.map(albumFromDTO) });
    }
    const topPlaylists = chartSection(res?.sections, "playlists");
    if (topPlaylists?.playlists?.length) {
      sections.push({
        title: topPlaylists.title || t("Top Playlists"),
        playlists: topPlaylists.playlists.map(playlistFromDTO),
      });
    }
    const sf = res?.storefront || (await storefront());
    return { title: t("Charts"), subtitle: sf.toUpperCase(), sections };
  }
  if (page === "recentlyAdded") return recentlyAdded();
  throw fail("unavailable", t("No such page"));
}

type RecentEntry = { kind: "album"; item: AmpAlbumDTO } | { kind: "playlist"; item: AmpPlaylistDTO };

/** What the listener added lately, kept a while. */
export function recentlyAdded(ahead = false): Promise<Browse> {
  return kept(
    "recentlyAdded",
    { maxAge: LIST_KEPT },
    async (pause, urgent) => {
      const entries = await allPages<RecentEntry>(
        async (offset, limit) => {
          const res = await ampCall<{
            albums?: AmpAlbumDTO[];
            playlists?: AmpPlaylistDTO[];
            total?: number;
            more?: boolean;
          }>("ampRecentlyAdded", { offset, limit }, { requireAuth: true });
          const items: RecentEntry[] = [
            ...(res?.albums ?? []).map((item) => ({ kind: "album" as const, item })),
            ...(res?.playlists ?? []).map((item) => ({ kind: "playlist" as const, item })),
          ];
          return { items, total: res?.total, more: res?.more };
        },
        { limit: 25, max: 100, pause, urgent },
      );
      await ensureCovers(entries.map((e) => (e.item.artworkUrl ? { url: e.item.artworkUrl } : undefined)));
      return {
        title: t("Recently Added"),
        sections: [
          {
            title: t("Albums"),
            albums: entries.filter((e) => e.kind === "album").map((e) => albumFromDTO(e.item)),
            empty: t("Nothing added lately"),
          },
          {
            title: t("Playlists"),
            playlists: entries.filter((e) => e.kind === "playlist").map((e) => playlistFromDTO(e.item)),
          },
        ],
      };
    },
    ahead,
  );
}
