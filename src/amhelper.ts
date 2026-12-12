// amhelper --remote: the pure-Go helper shipped with the plugin (helper/).
// Speaks line-framed JSONL over stdin/stdout for native Apple ID sign-in,
// in-process FairPlay ALAC/Atmos/AAC/HE-AAC playback, Sound Check loudness,
// macOS hardware sample-rate switching, and lazy private playlist cover proxy.

import { fail, type CodedError, type PlaybackDiagnostic, parseMediaUserToken, t } from "./util.ts";

export type AudioQuality = "hires" | "lossless" | "atmos-headphones" | "atmos-speakers" | "high" | "efficient";

export interface HelloResult {
  version: string;
  platform: string;
  arch: string;
  nativeSupported: boolean;
}

export type HelperEvent =
  | { event: "ended"; activation?: number; trackId: string; position: number; duration: number }
  | {
      event: "transitioned";
      after: number;
      activation: number;
      trackId: string;
      position: number;
      duration: number;
      overlapMs: number;
    }
  | { event: "error"; activation?: number; position?: number; trackId?: string; code?: string; message: string }
  | {
      event: "tokenRefreshed";
      token: string;
      region?: string;
      account?: string;
      accountId?: string;
      next?: number;
      refreshAt?: number;
    };

interface RpcError extends PlaybackDiagnostic {
  code?: string;
  message?: string;
}

interface RpcEnvelope {
  id?: number;
  ok?: boolean;
  result?: unknown;
  error?: RpcError;
  event?: string;
  activation?: number;
  after?: number;
  overlapMs?: number;
  trackId?: string;
  position?: number;
  duration?: number;
  code?: string;
  message?: string;
  token?: string;
  region?: string;
  account?: string;
  accountId?: string;
  next?: number;
  refreshAt?: number;
}

interface PendingCall {
  resolve: (value: unknown) => void;
  reject: (err: Error) => void;
  timer: ReturnType<typeof setTimeout>;
}

interface HelperSession {
  proc: HostProcess;
  hello: HelloResult;
  nextId: number;
  pending: Map<number, PendingCall>;
  lastConfig: string;
}

const VALID_QUALITIES = new Set<string>([
  "hires",
  "lossless",
  "atmos-headphones",
  "atmos-speakers",
  "high",
  "efficient",
]);

export function currentAudioQuality(): AudioQuality {
  const raw = host.setting("audioQuality").trim().toLowerCase();
  if (VALID_QUALITIES.has(raw)) return raw as AudioQuality;
  // Migration fallback for pre-0.4 losslessQuality setting.
  if (/^lossless$/i.test(host.setting("losslessQuality").trim())) return "lossless";
  return "hires";
}

export function soundCheckEnabled(): boolean {
  return !/^(off|no|false|0)$/i.test(host.setting("soundCheck").trim());
}

export function matchSampleRateEnabled(): boolean {
  return !/^(off|no|false|0)$/i.test(host.setting("matchSampleRate").trim());
}

const program = () => (host.platform === "windows" ? "bin/amhelper.exe" : "bin/amhelper");

let session: Promise<HelperSession> | null = null;
let missing = false;
const listeners = new Set<(ev: HelperEvent) => void>();

/** Whether this platform's zip came without amhelper, as far as is known. */
export const helperMissing = (): boolean => missing;

/** Subscribe to async push events (`ended`, `error`) from amhelper. */
export function onHelperEvent(listener: (ev: HelperEvent) => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export type AuthMode = "native" | "mut";

export function currentAuthMode(): AuthMode {
  const given = parseMediaUserToken(host.setting("mediaUserToken"));
  return given && !/[\s;,]/.test(given) ? "mut" : "native";
}

function soundProfile(): Record<string, unknown> {
  switch (host.setting("equalizer")) {
    case "bass":
      return { preampDb: -3, bands: [{ frequency: 85, q: 0.8, gainDb: 3 }] };
    case "vocal":
      return { preampDb: -2, bands: [{ frequency: 2400, q: 0.9, gainDb: 2 }] };
    default:
      return {};
  }
}

function buildConfig(): Record<string, unknown> {
  const native = host.storage.get<{ accountId?: string; signedOut?: boolean }>("nativeAccount");
  return {
    accountId: native?.accountId ?? "",
    signedOut: native?.signedOut ?? false,
    dataDir: host.dataDir,
    authMode: currentAuthMode(),
    audioQuality: currentAudioQuality(),
    qualityPolicy: { mode: host.setting("qualityPolicy").trim() },
    equalizer: soundProfile(),
    transitionMode: host.setting("transitions"),
    soundCheck: soundCheckEnabled(),
    matchSampleRate: matchSampleRateEnabled(),
    userToken: host.storage.get<string>("mediaUserToken") ?? "",
    devToken: host.storage.get<string>("devToken") ?? "",
    storefront: host.storage.get<string>("storefront") ?? "",
    language: host.language() === "zh-CN" ? "zh-Hans-CN" : "en-US",
    listeningHistory: !/^(off|no|false|0)$/i.test(host.setting("listeningHistory").trim()),
    songCacheMB: host.setting("songCache").trim() === "off" ? -1 : Number(host.setting("songCache").trim() || 0),
  };
}

function toRpcError(err: RpcError | undefined, fallback: string): Error {
  const rawMsg = err?.message || fallback;
  const msg = typeof host !== "undefined" && host?.t ? host.t(rawMsg) : rawMsg;
  const code = err?.code;
  let out: CodedError & { helperCode?: string };
  if (code === "signIn" || code === "setup" || code === "unavailable" || code === "unsupported") {
    out = fail(code, msg);
  } else {
    out = new Error(`amhelper: ${msg}`);
    if (code) out.helperCode = code;
  }
  // Authentication events have private fields. Only copy playback diagnostics.
  if (typeof err?.category === "string") out.category = err.category;
  if (typeof err?.status === "number") out.status = err.status;
  if (typeof err?.retryable === "boolean") out.retryable = err.retryable;
  if (typeof err?.retryAfterMs === "number") out.retryAfterMs = err.retryAfterMs;
  if (typeof err?.region === "boolean") out.region = err.region;
  return out;
}

function sendRaw<R>(s: HelperSession, method: string, params: Record<string, unknown>, timeoutMs = 30_000): Promise<R> {
  const id = s.nextId++;
  return new Promise<R>((resolve, reject) => {
    const timer = setTimeout(() => {
      s.pending.delete(id);
      reject(new Error(`amhelper: ${method} timed out`));
    }, timeoutMs);
    s.pending.set(id, {
      resolve: (v) => resolve(v as R),
      reject,
      timer,
    });
    try {
      s.proc.write(JSON.stringify({ id, method, params }) + "\n");
    } catch (e) {
      clearTimeout(timer);
      s.pending.delete(id);
      reject(e instanceof Error ? e : new Error(String(e)));
    }
  });
}

function startReadLoop(s: HelperSession): void {
  void (async () => {
    try {
      for (;;) {
        const line = await s.proc.readLine();
        if (line === null) break;
        const trimmed = line.trim();
        if (!trimmed) continue;
        let msg: RpcEnvelope;
        try {
          msg = JSON.parse(trimmed) as RpcEnvelope;
        } catch {
          continue;
        }
        if (typeof msg.id === "number") {
          const call = s.pending.get(msg.id);
          if (!call) continue;
          s.pending.delete(msg.id);
          clearTimeout(call.timer);
          if (msg.ok) call.resolve(msg.result);
          else call.reject(toRpcError(msg.error, "request failed"));
          continue;
        }
        if (msg.event === "transitioned" && typeof msg.trackId === "string" && msg.activation && msg.after) {
          const ev: HelperEvent = {
            event: "transitioned",
            activation: msg.activation,
            after: msg.after,
            trackId: msg.trackId,
            position: msg.position ?? 0,
            duration: msg.duration ?? 0,
            overlapMs: msg.overlapMs ?? 0,
          };
          for (const cb of listeners) {
            try {
              cb(ev);
            } catch {
              /* Keep the JSONL reader alive. */
            }
          }
        } else if (msg.event === "ended" && typeof msg.trackId === "string") {
          const ev: HelperEvent = {
            event: "ended",
            activation: msg.activation,
            trackId: msg.trackId,
            position: msg.position ?? 0,
            duration: msg.duration ?? 0,
          };
          for (const cb of listeners) {
            try {
              cb(ev);
            } catch {
              // Listener errors must not break the reader loop.
            }
          }
        } else if (msg.event === "tokenRefreshed" && typeof msg.token === "string") {
          const ev: HelperEvent = {
            event: "tokenRefreshed",
            token: msg.token,
            region: msg.region,
            account: msg.account,
            accountId: msg.accountId,
            next: msg.next,
            refreshAt: msg.refreshAt,
          };
          for (const cb of listeners) {
            try {
              cb(ev);
            } catch {
              // Listener errors must not break the reader loop.
            }
          }
        } else if (msg.event === "error") {
          const ev: HelperEvent = {
            event: "error",
            activation: msg.activation,
            position: msg.position,
            trackId: msg.trackId,
            code: msg.code,
            message: msg.message ?? "playback error",
          };
          for (const cb of listeners) {
            try {
              cb(ev);
            } catch {
              // Listener errors must not break the reader loop.
            }
          }
        }
      }
    } finally {
      const tail = s.proc.errorOutput().trim().split("\n").pop() ?? "exited";
      for (const [, call] of s.pending) {
        clearTimeout(call.timer);
        call.reject(new Error(`amhelper: ${tail}`));
      }
      s.pending.clear();
      if (session) {
        void session
          .then((cur) => {
            if (cur === s) session = null;
          })
          .catch(() => {});
      }
    }
  })();
}

async function start(): Promise<HelperSession> {
  let proc: HostProcess;
  try {
    proc = host.spawn(program(), ["--remote"]);
  } catch (e) {
    if (/allow/i.test((e as Error).message)) {
      throw fail("setup", t("Allow Apple Music to start programs in its settings, to play songs"));
    }
    missing = true;
    throw e;
  }
  missing = false;
  const s: HelperSession = {
    proc,
    hello: { version: "", platform: "", arch: "", nativeSupported: false },
    nextId: 1,
    pending: new Map(),
    lastConfig: "",
  };
  startReadLoop(s);
  try {
    const hello = await sendRaw<HelloResult>(s, "hello", {}, 5000);
    s.hello = hello;
    const cfg = buildConfig();
    const cfgJSON = JSON.stringify(cfg);
    await sendRaw(s, "configure", cfg, 10_000);
    s.lastConfig = cfgJSON;
  } catch (e) {
    proc.kill();
    throw e;
  }
  return s;
}

async function ensureSession(): Promise<HelperSession> {
  if (!session) {
    const started = start();
    session = started;
    started.catch(() => {
      if (session === started) session = null;
    });
  }
  const s = await session;
  const cfg = buildConfig();
  const cfgJSON = JSON.stringify(cfg);
  if (s.lastConfig !== cfgJSON) {
    await sendRaw(s, "configure", cfg, 10_000);
    s.lastConfig = cfgJSON;
  }
  return s;
}

/** Sends a JSONL RPC method call to amhelper --remote. */
export async function rpc<R = Record<string, unknown>>(
  method: string,
  params: Record<string, unknown> = {},
  timeoutMs = 30_000,
): Promise<R> {
  const s = await ensureSession();
  return sendRaw<R>(s, method, params, timeoutMs);
}

/** Returns amhelper's hello metadata (starting amhelper if needed). */
export async function helperHello(): Promise<HelloResult> {
  const s = await ensureSession();
  return s.hello;
}

/** Pushes updated settings/tokens to amhelper if it is already running. */
export async function reconfigure(): Promise<void> {
  if (!session) return;
  try {
    const s = await session;
    const cfg = buildConfig();
    const cfgJSON = JSON.stringify(cfg);
    if (s.lastConfig !== cfgJSON) {
      await sendRaw(s, "configure", cfg, 10_000);
      s.lastConfig = cfgJSON;
    }
  } catch {
    // Next RPC call will respawn or propagate any real startup error.
  }
}

/** Starts amhelper ahead of the first song. */
export function warmHelper(): void {
  if (!missing) void ensureSession().catch(() => {});
}
