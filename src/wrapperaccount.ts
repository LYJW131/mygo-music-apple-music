// Signing in as an account held by either a remote AMDL-Web wrapper-manager or
// the built-in local wrapper (amdl-vz on macOS Apple Silicon / native Linux),
// driven over amhelper --remote JSONL RPCs (`token`, `wrapperLoginStart`,
// `wrapperLoginWait`).

import { currentWrapperMode, hasRemoteWrapper, helperHello, helperMissing, reconfigure, rpc } from "./amhelper.ts";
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
}

interface LoginStartResult {
  loginUrl: string;
  sessionId: string;
}

interface LoginWaitResult {
  signedIn: boolean;
  token?: string;
  region?: string;
  account?: string;
  next?: number;
}

/** The account named in the settings, or "" for none. */
export const wrapperAccount = (): string => host.setting("wrapperAccount").trim();

/** The wrapper mode, address, and account named, as one key to detect changes. */
export const wrapperAndAccount = (): string =>
  `${currentWrapperMode()}\n${host.setting("wrapper").trim()}\n${wrapperAccount()}`;

const SOONEST = 60 * 1000;
const LATEST = 60 * 60 * 1000;
const RETRY = 5 * 60 * 1000;

export function askAt(nextRefresh: number): number {
  const wait = nextRefresh * 1000 + 5000 - Date.now();
  return Date.now() + Math.min(LATEST, Math.max(SOONEST, wait || LATEST));
}

/** Whether local wrapper mode should be used for sign-in and token retrieval. */
export async function shouldUseLocalWrapper(): Promise<boolean> {
  const mode = currentWrapperMode();
  if (mode === "remote") return false;
  if (mode === "auto" && hasRemoteWrapper()) return false;
  try {
    const hello = await helperHello();
    return !!hello.localWrapperSupported;
  } catch {
    return false;
  }
}

/** Asks the local or remote wrapper (via amhelper) for an account's media-user-token. */
export async function askWrapper(allowLocal = false): Promise<FromWrapper> {
  const mode = currentWrapperMode();
  const useLocal = allowLocal && (mode === "local" || (mode === "auto" && !hasRemoteWrapper()));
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
    next: askAt(res.next ?? 0),
    source: res.source ?? (useLocal ? "local" : "remote"),
  };
}

/** Interactive browser + 2FA sign-in into the built-in local wrapper via amhelper. */
export async function signInLocalWrapper(): Promise<FromWrapper> {
  // If local wrapper already has a valid account logged in, reuse it immediately.
  try {
    return await askWrapper(true);
  } catch (e) {
    if (codeOf(e) === "unsupported") throw e;
  }

  const { loginUrl, sessionId } = await rpc<LoginStartResult>("wrapperLoginStart");
  if (!loginUrl || !sessionId) throw new Error(t("Apple Music didn't sign you in"));

  host.openURL(loginUrl);
  const promptText = t("Finish signing in to Apple Music in your browser, including two-factor verification if asked.");
  if (host.signInPrompt) {
    void host.signInPrompt({ text: promptText, url: loginUrl }).catch(() => {});
  }

  const res = await rpc<LoginWaitResult>("wrapperLoginWait", { sessionId, timeoutMs: 300_000 }, 310_000);
  if (!res?.signedIn || !res.token) {
    throw new Error(t("Apple Music didn't sign you in"));
  }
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
      const got = await askWrapper(was.source === "local");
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
