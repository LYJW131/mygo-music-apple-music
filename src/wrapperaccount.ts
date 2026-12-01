// Signing in as an account held by either a remote AMDL-Web wrapper-manager or
// the built-in local wrapper (amdl-vz on macOS Apple Silicon / native Linux),
// driven over amhelper --remote JSONL RPCs (`token`, `wrapperSignIn`).

import { currentWrapperMode, helperMissing, reconfigure, rpc } from "./amhelper.ts";
import { codeOf, fail, t } from "./util.ts";

/** What the wrapper gave, kept in host.storage ("wrapperAccount") by its `of`. */
export interface FromWrapper {
  /** The effective wrapper mode, address, and account, as named when asked. */
  of: string;
  token: string;
  /** When to ask the wrapper again, in ms. */
  next: number;
  source?: "local" | "remote";
  /** Signing out keeps the token remembered but never signs back in by itself. */
  signedOut?: boolean;
}

type WrapperAccounts = Record<string, FromWrapper>;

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
export const wrapperAccount = (): string =>
  currentWrapperMode() === "remote" ? host.setting("wrapperAccount").trim() : "";

/** The effective source, wrapper address, and account named, as one key to detect changes. */
export const wrapperAndAccount = (): string =>
  `${currentWrapperMode()}
${host.setting("wrapper").trim()}
${wrapperAccount()}`;

function isFromWrapper(value: unknown): value is FromWrapper {
  const v = value as FromWrapper | null;
  return !!v && typeof v === "object" && typeof v.of === "string" && typeof v.token === "string";
}

/**
 * Reads the wrapper sign-ins remembered so far. Versions before they were
 * kept apart held just one object here; its `of` becomes its key.
 */
export function wrapperAccounts(): WrapperAccounts {
  const raw = host.storage.get<unknown>("wrapperAccount");
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return {};
  if (isFromWrapper(raw)) {
    // 0.3.x named the wrapper's account "<wrapper>\n<account>"; prefix "remote\n"
    // so an upgrading listener's remote wrapper sign-in carries over.
    const of = raw.of.startsWith("remote\n") || raw.of.startsWith("local\n") ? raw.of : `remote\n${raw.of}`;
    const entry: FromWrapper = { ...raw, of };
    const migrated: WrapperAccounts = { [of]: entry };
    host.storage.set("wrapperAccount", migrated);
    return migrated;
  }
  const out: WrapperAccounts = {};
  for (const [key, value] of Object.entries(raw)) {
    if (isFromWrapper(value)) out[key] = value;
  }
  return out;
}

function writeWrapperAccounts(all: WrapperAccounts): void {
  host.storage.set("wrapperAccount", all);
}

/** Remembers what the wrapper gave under the source+address+account it answers. */
export function rememberWrapperAccount(got: FromWrapper): void {
  const all = wrapperAccounts();
  all[got.of] = { ...got, signedOut: false };
  writeWrapperAccounts(all);
}

/** An explicit sign-out is for every wrapper sign-in, not only the active one. */
export function signOutWrapperAccounts(): void {
  const all = wrapperAccounts();
  for (const [of, one] of Object.entries(all)) {
    if (!one.signedOut) all[of] = { ...one, signedOut: true };
  }
  writeWrapperAccounts(all);
}

const SOONEST = 60 * 1000;
const LATEST = 60 * 60 * 1000;
const RETRY = 5 * 60 * 1000;

export function askAt(nextRefresh: number): number {
  const wait = nextRefresh * 1000 + 5000 - Date.now();
  return Date.now() + Math.min(LATEST, Math.max(SOONEST, wait || LATEST));
}

/** Whether sign-in uses the built-in wrapper. */
export function shouldUseLocalWrapper(): boolean {
  return currentWrapperMode() === "local";
}

/** Asks the local or remote wrapper (via amhelper) for an account's media-user-token. */
export async function askWrapper(): Promise<FromWrapper> {
  const mode = currentWrapperMode();
  const useLocal = mode === "local";
  if (mode === "none") throw fail("setup", t("This sign-in source doesn't use a wrapper"));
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
  if (helperMissing()) {
    throw fail(
      "unsupported",
      t("Signing in with the wrapper needs amhelper, which the plugin for this platform lacks"),
    );
  }
  let res: LoginWaitResult;
  try {
    res = await rpc<LoginWaitResult>("wrapperSignIn", { language: host.language() }, 600_000);
  } catch (e) {
    if (helperMissing()) {
      throw fail(
        "unsupported",
        t("Signing in with the wrapper needs amhelper, which the plugin for this platform lacks"),
      );
    }
    throw e;
  }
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

/** What the wrapper gave, while the listener is signed in with it. */
export function inUse(): FromWrapper | null {
  const token = host.storage.get<string>("mediaUserToken");
  if (!token) return null;
  return Object.values(wrapperAccounts()).find((one) => one.token === token) ?? null;
}

let renewing: Promise<string | null> | null = null;

function renew(): Promise<string | null> {
  renewing ??= (async () => {
    const was = inUse();
    if (!was || was.of !== wrapperAndAccount()) return null;
    try {
      const got = await askWrapper();
      if (inUse()?.token !== was.token) return null;
      rememberWrapperAccount(got);
      host.storage.set("mediaUserToken", got.token);
      void reconfigure();
      return got.token;
    } catch (e) {
      if (inUse()?.token === was.token) {
        const all = wrapperAccounts();
        all[was.of] = { ...was, next: Date.now() + RETRY };
        writeWrapperAccounts(all);
      }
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
