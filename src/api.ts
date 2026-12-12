// Thin RPC client forwarding all Apple Music AMP API calls to amhelper
// (backed by amcore-hiro-go's ampapi, ampapi/library, ampapi/browse, and lyrics).

import { rpc } from "./amhelper.ts";
import { renewIfDue, renewRefused } from "./nativeaccount.ts";
import { needAccount, signedIn, userToken } from "./session.ts";
import type { AmpStorefrontDTO } from "./types/apple.ts";
import { codeOf, fail, t } from "./util.ts";

export interface AmpCallOptions {
  /** Require a signed-in listener before contacting amhelper. */
  requireAuth?: boolean;
  /** RPC timeout in ms (default 30s). */
  timeoutMs?: number;
}

const signInAgain = () => fail("signIn", t("Apple Music didn't accept the sign-in. Sign in again."));

/**
 * Calls an `amp*` RPC on amhelper. Enforces sign-in upfront when requireAuth is
 * set, refreshes due native tokens in the background, and retries once after a
 * forced native token refresh if Apple rejects the current user token.
 */
export async function ampCall<R>(
  method: string,
  params: Record<string, unknown> = {},
  { requireAuth = false, timeoutMs = 30_000 }: AmpCallOptions = {},
): Promise<R> {
  if (requireAuth) needAccount();
  if (signedIn()) renewIfDue();
  let renewed = false;
  for (;;) {
    const mine = userToken();
    try {
      return await rpc<R>(method, params, timeoutMs);
    } catch (e) {
      if (codeOf(e) === "signIn" && mine) {
        if (!renewed && (await renewRefused(mine))) {
          renewed = true;
          continue;
        }
        throw signInAgain();
      }
      throw e;
    }
  }
}

/**
 * The storefront: the account's, once signed in; else the US.
 */
export async function storefront(): Promise<string> {
  if (!signedIn()) return "us";
  let sf = host.storage.get<string>("storefront");
  if (sf) return sf;
  const res = await ampCall<AmpStorefrontDTO>("ampStorefront", {}, { requireAuth: true });
  sf = res?.id;
  if (!sf) throw signInAgain();
  host.storage.set("storefront", sf);
  return sf;
}

/** How many pages of a list are asked for at once while the app waits for it. */
const PAGES_AT_ONCE = 3;

export interface PagedResult<T> {
  items: T[];
  total?: number;
  more?: boolean;
}

/**
 * Fetches every page of a paged RPC up to `max` items. In the background, asks
 * one page at a time, calling `pause` between pages. While the app waits for it
 * (`urgent()` true), fetches up to 3 pages at once once the first page reports total.
 */
export async function allPages<T>(
  fetchPage: (offset: number, limit: number) => Promise<PagedResult<T>>,
  {
    limit = 100,
    max = 1000,
    pause,
    urgent = () => true,
  }: {
    limit?: number;
    max?: number;
    pause?: () => Promise<void>;
    urgent?: () => boolean;
  } = {},
): Promise<T[]> {
  const out: T[] = [];
  let total: number | undefined;
  let size = 0;
  let offset = 0;
  let hasMore = true;

  while (hasMore && out.length < max) {
    if (out.length && pause) await pause();
    const offsets: number[] = [offset];
    if (urgent() && total !== undefined && size > 0 && offset > 0) {
      for (let i = 1; i < PAGES_AT_ONCE && offset + i * size < Math.min(total, max); i++) {
        offsets.push(offset + i * size);
      }
    }
    const pages = await Promise.all(offsets.map((off) => fetchPage(off, limit)));
    for (const page of pages) out.push(...(page.items ?? []));
    total ??= pages[0]?.total;
    size ||= pages[0]?.items?.length ?? 0;
    const last = pages[pages.length - 1];
    hasMore = !!last?.more && size > 0;
    offset = offsets[offsets.length - 1] + size;
  }
  return out.slice(0, max);
}
