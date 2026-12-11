// Native Apple ID session lifecycle backed by the in-process amcore-hiro-go
// engine inside amhelper --remote (`nativeSignIn`, `token`, `signOut`).

import { helperMissing, onHelperEvent, reconfigure, rpc } from "./amhelper.ts";
import { fail, t } from "./util.ts";

/** Cached native account state kept in host.storage ("nativeAccount"). */
export interface NativeAccount {
  account: string;
  accountId?: string;
  token: string;
  /** When to ask amhelper for a fresh token again, in ms. */
  next: number;
  /** Signing out keeps the flag so account() does not silently sign back in. */
  signedOut?: boolean;
}

interface TokenRpcResult {
  token?: string;
  region?: string;
  account?: string;
  accountId?: string;
  next?: number;
  refreshAt?: number;
}

interface LoginResult {
  signedIn: boolean;
  token?: string;
  region?: string;
  account?: string;
  accountId?: string;
  next?: number;
  refreshAt?: number;
}

const SOONEST = 60 * 1000;
const LATEST = 60 * 60 * 1000;
const RETRY = 5 * 60 * 1000;

export function askAt(nextRefresh: number): number {
  const wait = nextRefresh * 1000 + 5000 - Date.now();
  return Date.now() + Math.min(LATEST, Math.max(SOONEST, wait || LATEST));
}

function isNativeAccount(value: unknown): value is NativeAccount {
  const v = value as NativeAccount | null;
  return !!v && typeof v === "object" && typeof v.token === "string";
}

/**
 * Drops deprecated wrapper storage keys from pre-hiro upgrades cleanly so old
 * installations never stall on stale state.
 */
export function migrateLegacyStorage(): void {
  for (const legacyKey of ["wrapperAccount", "sourceChecked"]) {
    if (host.storage.get(legacyKey) !== undefined) {
      host.storage.remove(legacyKey);
    }
  }
}

export function storedNativeAccount(): NativeAccount | null {
  const raw = host.storage.get<unknown>("nativeAccount");
  return isNativeAccount(raw) ? raw : null;
}

export function rememberNativeAccount(got: NativeAccount): void {
  host.storage.set("nativeAccount", { ...got, signedOut: false });
}

export function markNativeSignedOut(): void {
  const cur = storedNativeAccount();
  host.storage.set("nativeAccount", {
    account: cur?.account ?? "",
    accountId: cur?.accountId,
    token: "",
    next: 0,
    signedOut: true,
  } satisfies NativeAccount);
  void rpc("signOut").catch(() => {});
}

function needHelperError(): Error {
  return fail("unsupported", t("Signing in to Apple Music needs amhelper, which the plugin for this platform lacks"));
}

/** Asks amhelper's in-process amcore.Manager for the current account's media-user-token. */
export async function fetchNativeToken(refresh = false): Promise<NativeAccount> {
  let res: TokenRpcResult;
  try {
    res = await rpc<TokenRpcResult>("token", refresh ? { refresh: true } : {});
  } catch (e) {
    if (helperMissing()) throw needHelperError();
    throw e;
  }
  if (!res?.token) throw new Error("amhelper: returned no token");
  return {
    account: res.account ?? "",
    accountId: res.accountId,
    token: res.token,
    next: res.refreshAt ?? askAt(res.next ?? 0),
  };
}

/** Interactive native Apple ID + 2FA sign-in via amhelper's desktop window. */
export async function signInNative(): Promise<NativeAccount> {
  if (helperMissing()) throw needHelperError();
  let res: LoginResult;
  try {
    res = await rpc<LoginResult>("nativeSignIn", { language: host.language() }, 600_000);
  } catch (e) {
    if (helperMissing()) throw needHelperError();
    throw e;
  }
  if (!res?.signedIn || !res.token) throw new Error(t("Apple Music didn't sign you in"));
  return {
    account: res.account ?? "",
    accountId: res.accountId,
    token: res.token,
    next: res.refreshAt ?? askAt(res.next ?? 0),
  };
}

/** What amcore.Manager gave while the listener is signed in natively. */
export function inUse(): NativeAccount | null {
  const token = host.storage.get<string>("mediaUserToken");
  if (!token) return null;
  const saved = storedNativeAccount();
  return saved && !saved.signedOut && saved.token === token ? saved : null;
}

let renewing: Promise<string | null> | null = null;

function renew(forceRefresh: boolean): Promise<string | null> {
  renewing ??= (async () => {
    const was = inUse();
    if (!was) return null;
    try {
      const got = await fetchNativeToken(forceRefresh);
      if (inUse()?.token !== was.token) return null;
      rememberNativeAccount(got);
      host.storage.set("mediaUserToken", got.token);
      void reconfigure();
      return got.token;
    } catch (e) {
      if (inUse()?.token === was.token) {
        host.storage.set("nativeAccount", { ...was, next: Date.now() + RETRY });
      }
      throw e;
    }
  })().finally(() => {
    renewing = null;
  });
  return renewing;
}

/** Refreshes the native media-user-token in the background once it is due. */
export function renewIfDue(): void {
  const k = inUse();
  if (k && Date.now() >= k.next && !renewing) renew(false).catch(() => {});
}

/**
 * After Apple refused a token: asks amcore.Manager to mint a fresh one and
 * retries the API request when a new token is returned.
 */
export async function renewRefused(refused: string): Promise<boolean> {
  if (inUse()?.token !== refused) return false;
  const got = await renew(true).catch(() => null);
  return !!got && got !== refused;
}

onHelperEvent((ev) => {
  if (ev.event !== "tokenRefreshed" || !ev.token) return;
  const cur = inUse();
  if (!cur) return;
  const next: NativeAccount = {
    account: ev.account || cur.account,
    accountId: ev.accountId || cur.accountId,
    token: ev.token,
    next: ev.refreshAt ?? askAt(ev.next ?? 0),
  };
  rememberNativeAccount(next);
  host.storage.set("mediaUserToken", ev.token);
  if (ev.region) host.storage.set("storefront", ev.region);
});
