// Stations: the listener's own, and those they played lately, via amhelper RPCs.

import { ampCall } from "./api.ts";
import { kept } from "./background.ts";
import { LIST_KEPT } from "./library.ts";
import { stationFromDTO, tracksFromDTO } from "./models.ts";
import { stationSongs } from "./prefetch.ts";
import { signedIn } from "./session.ts";
import type { AmpStationDTO, AmpTrackDTO } from "./types/apple.ts";
import type { Station, Track } from "./types/music.ts";
import { t } from "./util.ts";

export async function stations(_: unknown = undefined, ahead = false): Promise<Station[]> {
  if (!signedIn()) return [];
  return kept(
    "stations",
    { maxAge: LIST_KEPT },
    async () => {
      const res = await ampCall<{ personal?: AmpStationDTO[]; recent?: AmpStationDTO[] }>(
        "ampStations",
        { limit: 10 },
        { requireAuth: true },
      );
      const out: Station[] = [];
      for (const s of res?.personal ?? []) {
        out.push({ ...stationFromDTO(s), name: s.name || t("Your Station") });
      }
      for (const s of res?.recent ?? []) {
        if (!s.isLive && !out.some((o) => o.id === s.id)) out.push(stationFromDTO(s));
      }
      return out;
    },
    ahead,
  );
}

export async function stationNext({ id }: { id: string }): Promise<Track[]> {
  const res = await ampCall<{ tracks?: AmpTrackDTO[] }>("ampStationNext", { id, limit: 10 }, { requireAuth: true });
  const songs = tracksFromDTO(res?.tracks);
  stationSongs(id, songs);
  return songs;
}
