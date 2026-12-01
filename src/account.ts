// Signing in follows the source setting: Apple's web sign-in without a
// wrapper, or the wrapper mode the Wrapper Address selects. An address means
// the remote wrapper's held account; no address means the built-in wrapper's
// sign-in window. A media-user-token replaces sign-in on the web, and is the
// account with a remote wrapper while the wrapper only decrypts.

import { currentWrapperMode, helperHello, reconfigure } from "./amhelper.ts";
import { me, storefront } from "./api.ts";
import { art } from "./artwork.ts";
import { UA, WEB } from "./constants.ts";
import { forgetLibrary } from "./library.ts";
import { resetRemoteState } from "./remote.ts";
import { signedIn } from "./session.ts";
import type { Account } from "./types/music.ts";
import { codeOf, fail, t } from "./util.ts";
import {
  askWrapper,
  rememberWrapperAccount,
  shouldUseLocalWrapper,
  signInLocalWrapper,
  signOutWrapperAccounts,
  wrapperAccounts,
  wrapperAndAccount,
} from "./wrapperaccount.ts";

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
  // The built-in wrapper's sign-in window is the only sign-in it accepts.
  if (currentWrapperMode() === "local") return "";
  let given = host.setting("mediaUserToken").trim();
  const cookie = given.replace(/^cookie:\s*/i, "");
  if (/(^|[\s;])media-user-token=/.test(cookie)) given = cookieValue(cookie, "media-user-token");
  return given.replace(/^"(.*)"$/, "$1").trim();
}

export function useGivenToken(): void {
  const given = givenToken();
  const used = host.storage.get<string>("givenToken") ?? "";
  if (given === used) {
    // The setting wins again after a wrapper sign-in was active in between,
    // except after the listener explicitly signed out with it.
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

let failed: { of: string; at: number } | null = null;
const RETRY_AFTER = 60 * 1000;

export async function useWrapperAccount(force = false): Promise<void> {
  const all = wrapperAccounts();
  const mode = currentWrapperMode();
  const wanted = mode !== "none" && !givenToken() ? wrapperAndAccount() : "";
  const active = host.storage.get<string>("mediaUserToken") ?? "";

  if (!wanted) {
    // A wrapper account is not a web sign-in; a filled media-user-token is
    // put back by useGivenToken instead.
    if (!givenToken() && active && Object.values(all).some((one) => one.token === active)) forgetActive();
    return;
  }

  const kept = all[wanted];
  if (kept && !force) {
    if (kept.signedOut) {
      if (active) forgetActive();
      return;
    }
    if (active !== kept.token) keep(kept.token);
    return;
  }

  // The source chooses the sign-in strictly: until this wrapper mode has one,
  // the account of another source doesn't stand in for it. The built-in
  // wrapper never signs itself in without the listener asking it to.
  if (!kept || kept.signedOut) {
    if (active) forgetActive();
  }
  if (mode !== "remote") return;
  if (!force && failed?.of === wanted && Date.now() - failed.at < RETRY_AFTER) return;
  try {
    const got = await askWrapper();
    failed = null;
    rememberWrapperAccount(got);
    keep(got.token);
  } catch (e) {
    failed = { of: wanted, at: Date.now() };
    throw e;
  }
}

/** Forgets that the wrapper didn't answer, as its address or key changed. */
export function retryWrapper(): void {
  failed = null;
}

export async function signIn(): Promise<Account | null> {
  if (shouldUseLocalWrapper()) {
    let localReady = true;
    if (!host.setting("source").trim()) {
      try {
        localReady = (await helperHello()).localWrapperSupported;
      } catch (e) {
        if (codeOf(e) === "setup") throw e;
        localReady = false;
      }
    }
    if (localReady) {
      const got = await signInLocalWrapper();
      rememberWrapperAccount(got);
      keep(got.token);
      try {
        return await account();
      } catch (e) {
        if (codeOf(e) !== "signIn") throw e;
        throw fail(
          "setup",
          t("Apple Music didn't accept the token of the wrapper's account. Log it in to the wrapper again."),
        );
      }
    }
  }
  if (currentWrapperMode() === "remote" && !givenToken()) {
    await useWrapperAccount(true);
    try {
      return await account();
    } catch (e) {
      if (codeOf(e) !== "signIn") throw e;
      throw fail(
        "setup",
        t("Apple Music didn't accept the token of the wrapper's account. Log it in to the wrapper again."),
      );
    }
  }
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
          "Apple Music didn't accept the Media User Token in the settings. Paste a new one, or empty it to sign in here.",
        ),
      );
    }
  }
  if (!host.webSignIn) throw fail("unsupported", t("This version of MyGo Music can't show Apple's sign-in page"));
  const { cookie } = await host.webSignIn({
    url: `${WEB}/us/browse`,
    cookiesOf: WEB,
    until: ["media-user-token"],
    userAgent: UA,
  });
  const token = cookieValue(cookie ?? "", "media-user-token");
  if (!token) throw new Error(t("Apple Music didn't sign you in"));
  keep(token);
  return account();
}

export function signOut(): void {
  const active = host.storage.get<string>("mediaUserToken") ?? "";
  if (active && active === givenToken()) host.storage.set("givenTokenSignedOut", active);
  signOutWrapperAccounts();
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
    // Said as it was given; until then, whoever is signed in stays.
  }
  try {
    await useWrapperAccount();
  } catch {
    // Said as the listener signs in.
  }
  if (!signedIn()) return null;
  const [sf, p] = await Promise.all([storefront(), profile()]);
  return { id: sf, name: p.name ?? `Apple Music (${sf.toUpperCase()})`, imageUrl: p.imageUrl };
}
