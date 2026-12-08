// Native Apple ID sign-in and account profile state.
// Authentication, SAP signing, device provisioning, and FairPlay decryption
// all run in-process inside amhelper via amcore-hiro-go.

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

let syncFailedAt = 0;
const SYNC_RETRY_AFTER = 60 * 1000;

/** Resets background sync backoff (used on explicit sign-in or tests). */
export function resetAccountSync(): void {
  syncFailedAt = 0;
}

/**
 * Restores an existing native Apple ID session from amhelper's local state
 * directory when the plugin has no active token in host.storage yet (e.g.
 * after upgrading or clearing storage), unless the listener explicitly signed out.
 */
async function syncNativeAccount(): Promise<void> {
  migrateLegacyStorage();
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
  await syncNativeAccount();
  if (!signedIn()) return null;
  const [sf, p] = await Promise.all([storefront(), profile()]);
  return { id: sf, name: p.name ?? `Apple Music (${sf.toUpperCase()})`, imageUrl: p.imageUrl };
}
