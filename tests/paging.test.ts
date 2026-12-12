// Paging through paged AMP RPC results: foreground fetches up to 3 pages at
// once, while background fetches one page at a time pausing between them.
import assert from "node:assert/strict";
import { test } from "node:test";
import { allPages, type PagedResult } from "../src/api.ts";
import { kept } from "../src/background.ts";

const TOTAL = 451;
let now = 0;
let most = 0;
let limits: number[] = [];

async function fetchSongPage(offset: number, limit: number): Promise<PagedResult<{ id: string }>> {
  limits.push(limit);
  now++;
  most = Math.max(most, now);
  await new Promise((resolve) => setTimeout(resolve, 10));
  now--;
  const items = Array.from({ length: Math.max(0, Math.min(limit, TOTAL - offset)) }, (_, i) => ({
    id: `i.${offset + i}`,
  }));
  return { items, total: TOTAL, more: offset + limit < TOTAL };
}

const fresh = () => {
  most = 0;
  limits = [];
};
const inOrder = (items: { id: string }[]) => items.every((x, i) => x.id === `i.${i}`);

test("the app's pages come a few at once, each as long as the first, all in order", async () => {
  fresh();
  const items = await allPages(fetchSongPage, { limit: 100, max: 5000 });
  assert.equal(items.length, TOTAL);
  assert.ok(inOrder(items));
  assert.equal(most, 3);
  assert.ok(
    limits.every((l) => l === 100),
    `limits asked: ${limits}`,
  );
  assert.equal(limits.length, 5);
});

test("in the background, one page at a time, pausing between them", async () => {
  fresh();
  let pauses = 0;
  const pause = async () => void pauses++;
  const items = await allPages(fetchSongPage, { limit: 100, max: 5000, pause, urgent: () => false });
  assert.equal(items.length, TOTAL);
  assert.ok(inOrder(items));
  assert.equal(most, 1);
  assert.equal(pauses, 4);
});

test("a list fetched in the background that the app comes to ask for goes on a few pages at once", async () => {
  fresh();
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  const load = (pause: () => Promise<void>, urgent: () => boolean) =>
    allPages(fetchSongPage, { limit: 100, max: 5000, pause, urgent });
  const behind = kept("songs", { maxAge: 0 }, (pause, urgent) => load(() => pause().then(() => held), urgent), true);
  await new Promise((resolve) => setTimeout(resolve, 30));
  assert.equal(most, 1);
  const asked = kept("songs", { maxAge: 0 }, load);
  release();
  assert.equal(await asked, await behind);
  assert.equal((await asked).length, TOTAL);
  assert.equal(most, 3);
});
