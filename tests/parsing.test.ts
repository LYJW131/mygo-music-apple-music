// Pure TS utilities and DTO mappers (TTML, URL parsing, artist matching, and
// Sound Check now live natively in Go amcore-hiro-go and are tested in helper/).

import assert from "node:assert/strict";
import { test } from "node:test";
import { art, coverName, fileURL } from "../src/artwork.ts";
import { albumFromDTO, artistOfParts, playlistFromDTO, trackFromDTO } from "../src/models.ts";
import { parseMediaUserToken } from "../src/util.ts";

test("covers: catalog templates, blobstore UUID names, and file URLs", () => {
  assert.equal(
    art({ url: "https://is1-ssl.mzstatic.com/a/{w}x{h}bb.{f}" }),
    "https://is1-ssl.mzstatic.com/a/{size}x{size}bb.jpg",
  );
  assert.equal(art(undefined), undefined);
  assert.equal(
    coverName("https://store-030.blobstore.apple.com/sq/51/94/cc/5194CCF7-8d6a-655b-b9e2-00ef5180ed89/image?X-Amz=1"),
    "5194ccf7-8d6a-655b-b9e2-00ef5180ed89",
  );
  assert.equal(fileURL("/home/a b/cover.jpg"), "file:///home/a%20b/cover.jpg");
  assert.equal(fileURL("C:\\Users\\a\\cover.jpg"), "file:///C:/Users/a/cover.jpg");
});

test("parseMediaUserToken handles bare values, quotes, and Cookie headers", () => {
  assert.equal(parseMediaUserToken("Cookie: geo=US; media-user-token=AbC%2B%2F12%3D; itspod=55"), "AbC+/12=");
  assert.equal(parseMediaUserToken("cookie:media-user-token=Spaceless"), "Spaceless");
  assert.equal(parseMediaUserToken(' "XyZ" '), "XyZ");
  assert.equal(parseMediaUserToken(""), "");
});

test("DTO mapping: tracks, library uploads, unavailable items, albums, playlists", () => {
  const library = trackFromDTO({
    id: "1783644604",
    libraryId: "i.abc",
    name: "迷星叫",
    artistName: "MyGO!!!!!",
    albumId: "1783644603",
    albumName: "迷跡波",
    duration: 1000,
    url: "https://music.apple.com/jp/album/x/1783644603?i=1783644604",
    unavailable: false,
  });
  assert.equal(library.id, "1783644604");
  assert.equal(library.album.id, "1783644603");
  assert.equal(library.artists?.[0].id, "of:songs:1783644604:MyGO!!!!!");
  assert.deepEqual(artistOfParts(library.artists![0].id), { type: "songs", of: "1783644604", name: "MyGO!!!!!" });
  assert.deepEqual(artistOfParts("of:albums:42:A: B"), { type: "albums", of: "42", name: "A: B" });
  assert.equal(artistOfParts("name:LiSA"), null);
  assert.equal(library.unavailable, false);

  const upload = trackFromDTO({
    id: "i.xyz",
    libraryId: "i.xyz",
    name: "mine",
    artistName: "Me",
    albumName: "",
    duration: 2000,
    uploaded: true,
    unavailable: false,
  });
  assert.equal(upload.id, "i.xyz");
  assert.equal(upload.unavailable, false);

  const gone = trackFromDTO({
    id: "i.old",
    name: "gone",
    artistName: "",
    albumName: "",
    duration: 0,
    unavailable: true,
  });
  assert.equal(gone.unavailable, true);

  assert.equal(albumFromDTO({ id: "42", libraryId: "l.abc", name: "Alb" }).id, "42");
  const pl = playlistFromDTO({ id: "p.mine", name: "Mine", mine: true, saved: false, trackCount: 3 });
  assert.equal(pl.mine, true);
  assert.equal(pl.saved, false);
  assert.equal(pl.trackCount, 3);
});
