/**
 * What the app does with an error a plugin throws, by its code: signIn asks
 * the listener to sign in, setup sends them to the plugin's settings,
 * unavailable and unsupported say so. Without a code it's shown as it is.
 */
export type FailCode = "signIn" | "setup" | "unavailable" | "unsupported";

export interface PlaybackDiagnostic {
  category?: string;
  status?: number;
  retryable?: boolean;
  retryAfterMs?: number;
  region?: boolean;
}

export interface CodedError extends Error, PlaybackDiagnostic {
  code?: FailCode;
}

export function fail(code: FailCode, message?: string): CodedError {
  const e: CodedError = new Error(message || code);
  e.code = code;
  return e;
}

export const codeOf = (e: unknown): FailCode | undefined => (e as CodedError | null)?.code;

/** The text in the listener's language. */
export const t = (text: string): string => host.t(text);

export const sleep = (ms: number): Promise<void> => new Promise((resolve) => setTimeout(resolve, ms));

export const isCatalogID = (id: string): boolean => /^\d+$/.test(id);

/** A song of the listener's library, by its library ID: one they uploaded plays by it. */
export const isLibrarySong = (id: string): boolean => /^i\.[\w-]+$/.test(id);

/**
 * Extracts a media-user-token from a bare value, a quoted string, or a
 * Cookie header containing `media-user-token=...`.
 */
export function parseMediaUserToken(raw: string): string {
  let given = raw.trim();
  const cookie = given.replace(/^cookie:\s*/i, "");
  if (/(^|[\s;])media-user-token=/.test(cookie)) {
    for (const part of cookie.split(";")) {
      const at = part.indexOf("=");
      if (at > 0 && part.slice(0, at).trim() === "media-user-token") {
        given = decodeURIComponent(part.slice(at + 1).trim());
        break;
      }
    }
  }
  return given.replace(/^"(.*)"$/, "$1").trim();
}
