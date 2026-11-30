// Signing in as an account held by either a remote AMDL-Web wrapper-manager or
// the built-in local wrapper (amdl-vz on macOS Apple Silicon / native Linux),
// driven over amhelper --remote JSONL RPCs (`token`, `wrapperSignIn`).

import { currentSource, hasRemoteWrapper, helperMissing, reconfigure, rpc } from "./amhelper.ts";
import { codeOf, fail, t } from "./util.ts";

/** What the wrapper gave, kept in host.storage ("wrapperAccount"). */
export interface FromWrapper {
  /** The wrapper mode, address, and account, as named when asked. */
  of: string;
  token: string;
  /** When to ask the wrapper again, in ms. */
  next: number;
  source?: "local" | "remote";
}

interface TokenRpcResult {
  token?: string;
  region?: string;
  account?: string;
  source?: "local" | "remote";
  next?: number;
  refreshAt?: number;
}

interface LoginWaitResult {
  signedIn: boolean;
  token?: string;
  region?: string;
  account?: string;
  next?: number;
}

/** The account named in the settings. It applies only to a remote wrapper. */
export const wrapperAccount = (): string => (currentSource() === "remote" ? host.setting("wrapperAccount").trim() : "");

/** The source, wrapper address, and account named, as one key to detect changes. */
export const wrapperAndAccount = (): string =>
  `${currentSource()}
${host.setting("wrapper").trim()}
${wrapperAccount()}`;

const SOONEST = 60 * 1000;
const LATEST = 60 * 60 * 1000;
const RETRY = 5 * 60 * 1000;

export function askAt(nextRefresh: number): number {
  const wait = nextRefresh * 1000 + 5000 - Date.now();
  return Date.now() + Math.min(LATEST, Math.max(SOONEST, wait || LATEST));
}

/** Whether sign-in uses the built-in wrapper. */
export async function shouldUseLocalWrapper(): Promise<boolean> {
  return currentSource() === "local";
}

/** Asks the local or remote wrapper (via amhelper) for an account's media-user-token. */
export async function askWrapper(): Promise<FromWrapper> {
  const mode = currentSource();
  const useLocal = mode === "local";
  if (mode === "") throw fail("setup", t("This sign-in source doesn't use a wrapper"));
  if (!useLocal && !hasRemoteWrapper()) {
    throw fail("setup", t("Set the Wrapper Address too, to sign in with an account the wrapper holds"));
  }
  const of = wrapperAndAccount();
  let res: TokenRpcResult;
  try {
    res = await rpc<TokenRpcResult>("token", { account: wrapperAccount() });
  } catch (e) {
    if (helperMissing()) {
      throw fail(
        "unsupported",
        t("Signing in with the wrapper needs amhelper, which the plugin for this platform lacks"),
      );
    }
    const helperCode = (e as { helperCode?: string }).helperCode;
    if (helperCode === "account" || (codeOf(e) === "setup" && /account/i.test((e as Error).message))) {
      if (/^[a-z]{2}$/i.test(wrapperAccount())) {
        throw Object.assign(
          fail(
            "setup",
            t(
              "Wrapper Account no longer takes a region code. Enter the account's Apple ID or instance ID, or leave it empty for the first account.",
            ),
          ),
          { notHeld: true },
        );
      }
      throw Object.assign(
        fail("setup", `${t("Check the Wrapper Account in the settings")} (${(e as Error).message})`),
        {
          notHeld: true,
        },
      );
    }
    throw e;
  }
  if (!res?.token) throw new Error("amhelper: wrapper returned no token");
  return {
    of,
    token: res.token,
    next: res.refreshAt ?? askAt(res.next ?? 0),
    source: res.source ?? (useLocal ? "local" : "remote"),
  };
}

/** Interactive sign-in into the built-in wrapper through its native window. */
export async function signInLocalWrapper(): Promise<FromWrapper> {
  try {
    return await askWrapper();
  } catch (e) {
    if (codeOf(e) === "unsupported") throw e;
  }
  const res = await rpc<LoginWaitResult>("wrapperSignIn", { language: host.language() }, 310_000);
  if (!res?.signedIn || !res.token) throw new Error(t("Apple Music didn't sign you in"));
  return {
    of: wrapperAndAccount(),
    token: res.token,
    next: askAt(res.next ?? 0),
    source: "local",
  };
}

/** Whether the error is the wrapper not holding the account named, or it not being ready. */
export const notHeld = (e: unknown): boolean => !!(e as { notHeld?: boolean } | null)?.notHeld;

const kept = (): FromWrapper | null => host.storage.get<FromWrapper>("wrapperAccount") ?? null;

/** What the wrapper gave, while the listener is signed in with it. */
export function inUse(): FromWrapper | null {
  const k = kept();
  return k && k.token === host.storage.get<string>("mediaUserToken") ? k : null;
}

let renewing: Promise<string | null> | null = null;

function renew(): Promise<string | null> {
  renewing ??= (async () => {
    const was = inUse();
    if (!was || was.of !== wrapperAndAccount()) return null;
    try {
      const got = await askWrapper();
      if (inUse()?.token !== was.token) return null;
      host.storage.set("wrapperAccount", got);
      host.storage.set("mediaUserToken", got.token);
      void reconfigure();
      return got.token;
    } catch (e) {
      if (inUse()?.token === was.token) host.storage.set("wrapperAccount", { ...was, next: Date.now() + RETRY });
      throw e;
    }
  })().finally(() => {
    renewing = null;
  });
  return renewing;
}

/** Asks the wrapper again, in the background, once the token it gave is due. */
export function renewIfDue(): void {
  const k = inUse();
  if (k && Date.now() >= k.next && !renewing) renew().catch(() => {});
}

/**
 * After Apple refused the token: whether the wrapper gives another, which is
 * then used, as its own refresh may have replaced the one refused.
 */
export async function renewRefused(refused: string): Promise<boolean> {
  if (inUse()?.token !== refused) return false;
  const got = await renew().catch(() => null);
  return !!got && got !== refused;
}
