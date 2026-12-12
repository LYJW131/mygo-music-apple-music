// Listener session token accessors. Developer tokens and AMP API auth are
// owned by amhelper (amcore-hiro-go/ampapi).

import { fail } from "./util.ts";

export function userToken(): string {
  return host.storage.get<string>("mediaUserToken") ?? "";
}

export const signedIn = (): boolean => !!userToken();

export function needAccount(): void {
  if (!signedIn()) throw fail("signIn");
}
