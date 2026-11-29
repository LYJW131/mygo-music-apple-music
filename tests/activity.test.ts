// Ringo-parity MusicKit play reporting: start, pause (3), resume, scrub (12/13),
// skip forward (2), skip backward (14), changed item (5), and natural end (7).
import assert from "node:assert/strict";
import { test } from "node:test";

const jwt = `x.${btoa(JSON.stringify({ exp: Date.now() / 1000 + 86400 }))}.y`;
const storage = new Map<string, unknown>([
  ["devToken", jwt],
  ["mediaUserToken", "token"],
  ["storefront", "jp"],
]);
const settings: Record<string, string> = {};
(globalThis as any).host = {
  storage: {
    get: (k: string) => storage.get(k),
    set: (k: string, v: unknown) => void storage.set(k, v),
    remove: (k: string) => void storage.delete(k),
  },
  setting: (k: string) => settings[k] ?? "",
  t: (text: string) => text,
};

interface Sent {
  headers: Headers;
  body: { client_id: string; event_type: string; data: Record<string, any>[] };
}
let sent: Sent[] = [];
let lookups: string[] = [];
globalThis.fetch = (async (input: string | URL, init?: RequestInit) => {
  const url = new URL(String(input));
  const song = url.pathname.match(/^\/v1\/catalog\/jp\/songs\/(\d+)$/);
  if (song) {
    lookups.push(song[1]);
    return new Response(
      JSON.stringify({ data: [{ id: song[1], type: "songs", attributes: { durationInMillis: 300000 } }] }),
    );
  }
  assert.equal(String(input), "https://universal-activity-service.itunes.apple.com/play");
  assert.equal(init?.method, "POST");
  sent.push({ headers: new Headers(init?.headers), body: JSON.parse(String(init?.body)) });
  return new Response("{}", { headers: { "content-type": "application/json" } });
}) as typeof fetch;

const {
  onStart,
  onPause,
  onResume,
  onSeek,
  onEnd,
  noteDuration,
  resetActivity,
  END_PAUSED,
  END_SCRUB_BEGIN,
  END_SCRUB_END,
  END_NATURAL_END,
  END_SKIPPED_FORWARDS,
  END_SKIPPED_BACKWARDS,
  END_CHANGED_ITEM,
} = await import("../src/activity.ts");

const take = () => {
  const out = sent;
  sent = [];
  return out;
};

const events = () => {
  const out = take();
  for (const r of out) assert.equal(r.body.data.length, 1, "one event to a request");
  return out.map((r) => r.body.data[0]);
};

test("start, pause (3), resume, scrub (12/13), and natural end (7) follow Ringo's MusicKit state machine", async () => {
  resetActivity();
  noteDuration("1783644617", 256613);

  await onStart("1783644617", 0, 256613);
  const [req] = take();
  assert.equal(req.headers.get("authorization"), `Bearer ${jwt}`);
  assert.equal(req.headers.get("media-user-token"), "token");
  assert.equal(req.body.client_id, "JSCLIENT");
  assert.equal(req.body.event_type, "JSPLAY");
  const start = req.body.data[0];
  assert.equal(start["event-type"], 1);
  assert.deepEqual(start.ids, { "subscription-adam-id": "1783644617" });
  assert.equal(start["media-duration-in-milliseconds"], 256613);
  assert.equal(start["start-position-in-milliseconds"], 0);
  assert.equal(start["store-front"], "jp");
  assert.equal(start["source-type"], 16);
  assert.match(start["persistent-id"], /^[0-9a-f]{16}$/);
  assert.equal(start["event-reason-hint-type"], 0);

  // Pause at 42.7s -> END_PAUSED (3) from 0 to 42000.
  await onPause("1783644617", 42700);
  // Second pause while already paused is a no-op.
  await onPause("1783644617", 42700);
  const [paused] = events();
  assert.equal(paused["event-type"], 0);
  assert.equal(paused["end-reason-type"], END_PAUSED);
  assert.equal(paused["start-position-in-milliseconds"], 0);
  assert.equal(paused["end-position-in-milliseconds"], 42000);

  // Resume at 42.7s -> PLAY_START at 42000 with hint 0.
  await onResume("1783644617", 42700);
  const [resumed] = events();
  assert.equal(resumed["event-type"], 1);
  assert.equal(resumed["start-position-in-milliseconds"], 42000);
  assert.equal(resumed["event-reason-hint-type"], 0);

  // Seek from 65.4s to 120.9s -> END_SCRUB_BEGIN (12: 42000->65000) + END_SCRUB_END (13: 65000->120000).
  await onSeek("1783644617", 65400, 120900);
  const [scrubBegin, scrubEnd] = events();
  assert.equal(scrubBegin["event-type"], 0);
  assert.equal(scrubBegin["end-reason-type"], END_SCRUB_BEGIN);
  assert.equal(scrubBegin["start-position-in-milliseconds"], 42000);
  assert.equal(scrubBegin["end-position-in-milliseconds"], 65000);
  assert.equal(scrubEnd["event-type"], 0);
  assert.equal(scrubEnd["end-reason-type"], END_SCRUB_END);
  assert.equal(scrubEnd["start-position-in-milliseconds"], 65000);
  assert.equal(scrubEnd["end-position-in-milliseconds"], 120000);

  // Natural EOF -> END_NATURAL_END (7) from 120000 to exact duration 256613.
  await onEnd("1783644617", 256613, "natural");
  const [ended] = events();
  assert.equal(ended["event-type"], 0);
  assert.equal(ended["end-reason-type"], END_NATURAL_END);
  assert.equal(ended["start-position-in-milliseconds"], 120000);
  assert.equal(ended["end-position-in-milliseconds"], 256613);
});

test("skip forward (2), skip backward (14), changed item (5), and container hints", async () => {
  resetActivity();
  const { listed } = await import("../src/prefetch.ts");
  const song = (id: string) => ({ id, name: id, album: { id: "", name: "" }, duration: 100000 });
  listed([song("11"), song("12")], undefined, {
    type: 3,
    ids: { "album-adam-id": "10" },
    feature: "new / album_detail",
  });
  listed([song("21")], undefined, { type: 2, ids: { "universal-library-id": "p.x" } });

  await onStart("11", 0, 100000);
  await onEnd("11", 15900, "next");
  await onStart("12", 0, 100000);
  await onEnd("12", 8200, "prev");
  await onStart("11", 0, 100000);
  await onEnd("11", 5100, "changed");
  await onStart("21", 0, 100000);

  const evs = events();
  assert.equal(evs[0]["event-reason-hint-type"], 1, "first album play sets container-changed hint");
  assert.equal(evs[0]["container-type"], 3);
  assert.deepEqual(evs[0]["container-ids"], { "album-adam-id": "10" });
  assert.equal(evs[0]["feature-name"], "new / album_detail");
  assert.equal(evs[1]["end-reason-type"], END_SKIPPED_FORWARDS);
  assert.equal(evs[1]["end-position-in-milliseconds"], 15000);
  assert.equal(evs[2]["event-reason-hint-type"], 0, "same container has hint 0");
  assert.equal(evs[3]["end-reason-type"], END_SKIPPED_BACKWARDS);
  assert.equal(evs[3]["end-position-in-milliseconds"], 8000);
  assert.equal(evs[5]["end-reason-type"], END_CHANGED_ITEM);
  assert.equal(evs[6]["container-type"], 2);
  assert.deepEqual(evs[6]["container-ids"], { "universal-library-id": "p.x" });
  assert.equal(evs[6]["event-reason-hint-type"], 1);
});

test("unknown track duration is fetched from catalog; off setting or signed-out sends nothing", async () => {
  resetActivity();
  lookups = [];
  await onStart("1880587625", 0);
  const [ev] = events();
  assert.equal(ev["media-duration-in-milliseconds"], 300000);
  assert.deepEqual(lookups, ["1880587625"]);

  settings.listeningHistory = " OFF ";
  await onPause("1880587625", 10000);
  await onStart("1783644617", 0, 100000);
  assert.equal(take().length, 0);
  settings.listeningHistory = "";

  storage.delete("mediaUserToken");
  await onStart("1783644617", 0, 100000);
  assert.equal(take().length, 0);
  storage.set("mediaUserToken", "token");
});
