// Apple Music sign-in and account profile state.
// Default sign-in uses the native Apple ID + 2FA window powered in-process by
// amcore-hiro-go for lossless/Atmos playback. Optionally, pasting a
// media-user-token in settings signs in directly in MUT mode (256 kbps AAC).

import { reconfigure } from "./amhelper.ts";
import { me, storefront } from "./api.ts";
import { art } from "./artwork.ts";
import { forgetLibrary } from "./library.ts";
import {
  fetchNativeToken,
  markNativeSignedOut,
  migrateLegacyStorage,
  rememberNativeAccount,
  signInNative,
  storedNativeAccount,
} from "./nativeaccount.ts";
import { resetRemoteState } from "./remote.ts";
import { signedIn } from "./session.ts";
import type { Account } from "./types/music.ts";
import { codeOf, fail, t } from "./util.ts";

function cookieValue(cookie: string, name: string): string {
  for (const part of cookie.split(";")) {
    const at = part.indexOf("=");
    if (at > 0 && part.slice(0, at).trim() === name) return decodeURIComponent(part.slice(at + 1).trim());
  }
  return "";
}

function keep(token: string): void {
  host.storage.set("mediaUserToken", token);
  host.storage.remove("storefront");
  host.storage.remove("profile");
  forgetLibrary();
  void reconfigure();
}

function forgetActive(): void {
  host.storage.remove("mediaUserToken");
  host.storage.remove("storefront");
  host.storage.remove("profile");
  forgetLibrary();
  resetRemoteState();
  void reconfigure();
}

export function givenToken(): string {
  let given = host.setting("mediaUserToken").trim();
  const cookie = given.replace(/^cookie:\s*/i, "");
  if (/(^|[\s;])media-user-token=/.test(cookie)) given = cookieValue(cookie, "media-user-token");
  return given.replace(/^"(.*)"$/, "$1").trim();
}

export function useGivenToken(): void {
  const given = givenToken();
  const used = host.storage.get<string>("givenToken") ?? "";
  if (given === used) {
    // Re-apply the setting after a native sign-in was active, unless the
    // listener explicitly signed out while this token was configured.
    if (
      given &&
      host.storage.get<string>("mediaUserToken") !== given &&
      host.storage.get<string>("givenTokenSignedOut") !== given
    ) {
      keep(given);
    }
    return;
  }
  if (given && /[\s;,]/.test(given)) {
    throw fail("setup", t("That isn't a media-user-token: paste the value of the media-user-token cookie"));
  }
  if (given) {
    host.storage.remove("givenTokenSignedOut");
    host.storage.set("givenToken", given);
    keep(given);
    return;
  }
  host.storage.remove("givenToken");
  host.storage.remove("givenTokenSignedOut");
  if (used && host.storage.get<string>("mediaUserToken") === used) forgetActive();
}

let syncFailedAt = 0;
const SYNC_RETRY_AFTER = 60 * 1000;

/** Resets background sync backoff (used on explicit sign-in or tests). */
export function resetAccountSync(): void {
  syncFailedAt = 0;
}

/**
 * Restores an existing native Apple ID session from amhelper's local state
 * directory when the plugin has no active token in host.storage yet (e.g.
 * after upgrading or clearing MUT), unless the listener explicitly signed out.
 */
async function syncNativeAccount(): Promise<void> {
  migrateLegacyStorage();
  if (givenToken()) return;
  const saved = storedNativeAccount();
  const active = host.storage.get<string>("mediaUserToken") ?? "";
  if (saved?.signedOut) {
    if (active) forgetActive();
    return;
  }
  if (active) return;
  if (saved?.token) {
    keep(saved.token);
    return;
  }
  if (syncFailedAt && Date.now() - syncFailedAt < SYNC_RETRY_AFTER) return;
  try {
    const got = await fetchNativeToken(false);
    syncFailedAt = 0;
    rememberNativeAccount(got);
    keep(got.token);
  } catch {
    syncFailedAt = Date.now();
  }
}

export async function signIn(): Promise<Account | null> {
  migrateLegacyStorage();
  resetAccountSync();
  if (givenToken()) {
    host.storage.remove("givenTokenSignedOut");
    useGivenToken();
    keep(givenToken());
    try {
      return await account();
    } catch (e) {
      if (codeOf(e) !== "signIn") throw e;
      throw fail(
        "setup",
        t(
          "Apple Music didn't accept the Media User Token in the settings. Paste a new one, or empty it to sign in with Apple ID.",
        ),
      );
    }
  }
  const got = await signInNative();
  rememberNativeAccount(got);
  keep(got.token);
  try {
    return await account();
  } catch (e) {
    if (codeOf(e) !== "signIn") throw e;
    throw fail("signIn", t("Apple Music didn't accept the sign-in. Sign in again."));
  }
}

export function signOut(): void {
  const active = host.storage.get<string>("mediaUserToken") ?? "";
  if (active && active === givenToken()) {
    host.storage.set("givenTokenSignedOut", active);
    forgetActive();
    return;
  }
  markNativeSignedOut();
  forgetActive();
}

interface Profile {
  name?: string;
  imageUrl?: string;
  at: number;
}

const PROFILE_KEPT = 24 * 60 * 60 * 1000;

async function profile(): Promise<Profile> {
  const kept = host.storage.get<Profile>("profile");
  if (kept && Date.now() - kept.at < PROFILE_KEPT) return kept;
  const [social, own] = await Promise.all([me("/social-profile").catch(() => null), me("/account").catch(() => null)]);
  const a = social?.data?.[0]?.attributes;
  const found: Profile = {
    name: a?.name || undefined,
    imageUrl: art(a?.artwork ?? own?.data?.[0]?.attributes?.avatarArtwork)?.replace("{size}x{size}", "300x300"),
    at: Date.now(),
  };
  if (social || own) host.storage.set("profile", found);
  return found;
}

export async function account(): Promise<Account | null> {
  try {
    useGivenToken();
  } catch {
    // Surfaced on setSetting / signIn; until then keep current state intact.
  }
  await syncNativeAccount();
  if (!signedIn()) return null;
  const [sf, p] = await Promise.all([storefront(), profile()]);
  return { id: sf, name: p.name ?? `Apple Music (${sf.toUpperCase()})`, imageUrl: p.imageUrl };
}
