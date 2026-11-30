# Apple Music for MyGo Music

[![Install in MyGo Music](docs/install-badge.en.svg)](https://lyjw131.github.io/mygo-music-apple-music/install.html)

Search and play Apple Music in [MyGo Music](https://github.com/egoist/mygo-music). Without a wrapper it plays 256 kbps
AAC; with one, Hi-Res Lossless ALAC up to 24-bit/192 kHz, Dolby Atmos and HE-AAC. On macOS with Apple silicon the
plugin brings its own local wrapper, with nothing to set up (see [below](#lossless)).

[中文](README.md)

## Install and use

1. Click the badge above, and MyGo Music asks to install it; or paste `https://github.com/LYJW131/mygo-music-apple-music` in
   Settings > Plugins > `+`.
2. Choose **Apple Music** as the source.
3. Allow Apple Music to start programs in Settings > Plugins > Apple Music. The plugin's own `amhelper` decrypts songs
   on this machine and plays them itself, not through MyGo Music's player, so its 48 kHz output doesn't apply and
   there's no ffmpeg to install. On a platform it doesn't come for, such as Windows on arm64, nothing plays.
4. Sign in with an Apple account that has a subscription. On macOS with Apple silicon and no **Wrapper Address** set,
   signing in opens the built-in wrapper's local sign-in page in your browser (two-factor codes work), and the same
   account then plays lossless; see [below](#lossless). For an account that signs in with a passkey or security key,
   see [below](#media-user-token).

<a id="media-user-token"></a>

### Signing in with a media-user-token

MyGo Music's sign-in window can't use passkeys. Sign in in your own browser instead, and give the plugin its token:

1. On [music.apple.com](https://music.apple.com), signed in, open the developer tools (F12) and copy the value of
   `media-user-token` under Application (Storage) > Cookies > `https://music.apple.com`.
2. Paste it in Settings > Plugins > Apple Music > **Media User Token**. The whole cookie header works too.

That signs you in; emptying it signs you out. When the token runs out (usually after some months), copy and paste a new
one.

<a id="wrapper-account"></a>

### Signing in with the wrapper's account

If your account is logged in to a [wrapper-manager](#lossless) already, you needn't sign in to the plugin as well: put
the account's Apple ID in **Wrapper Account**. The plugin asks the wrapper for the account's media-user-token through
`amhelper`, and the wrapper refreshes the token on its own. It needs [AMDL-Web](https://github.com/AMDL-Web)'s
[wrapper](https://github.com/AMDL-Web/wrapper).

- **Several accounts**: your Apple ID names the one to use, or a country or region code such as `jp` the wrapper's
  first ready account there.
- A **Media User Token** in the settings goes first. Emptying **Wrapper Account** signs you out.

## Features

- Home recommendations, recently played, stations, library albums, library playlists, recently added.
- Adding songs to Favorite Songs.
- Adding to the library and removing from it.
- Creating, renaming and deleting playlists, and adding, removing and reordering their songs.
- Playing songs you uploaded to your library (through `amhelper`).
- Full lyrics, word by word where Apple has them, with translations. The account shows your Apple Music name and
  picture.
- Optional Lossless, Hi-Res Lossless, Dolby Atmos (for headphones or speakers) and HE-AAC, falling back to AAC without
  a wrapper or when a song can't be had.
- The plugin's **Sound Check** setting (on by default) plays songs as loud as each other, by the track and album
  loudness Apple measured.
- Songs played in MyGo Music count toward your listening history as in Apple's own apps: pausing, resuming, seeking and
  playing out are reported at the real position, and songs played from an album or playlist page show in Recently
  Played. Type `off` in the plugin's **Use Listening History** setting to stop it.

<a id="lossless"></a>

## Lossless and Hi-Res Lossless

### How it works

It needs a `wrapper` signed in to an account with a subscription. The plugin's own `amhelper` gets the key templates
from it, decrypts the song on this machine as it downloads, and plays it.

### The built-in local wrapper (macOS on Apple silicon)

The plugin comes with `amdl-vz`, which runs wrapper-manager in a small virtual machine through macOS's Virtualization
framework, with nothing else to deploy.

1. Leave **Wrapper Mode** on **Automatic** (or choose **Local (Built-in Wrapper)**), and **Wrapper Address** empty.
2. Sign in, on the local sign-in page that opens in your browser, entering a two-factor code if asked. You stay signed
   in after that.
3. Choose a level in the plugin's **Audio Quality** setting.

The virtual machine starts only when it's needed (in a second or two) and shuts down after 5 idle minutes, so it holds
no memory in between.

### A remote wrapper

1. Run a wrapper-manager (see below) and sign in to your Apple Music account in it (it needn't be the account in the
   app, but in a different country or region some songs and their keys may not be available).
2. In Settings > Plugins > Apple Music, set **Wrapper Address**, and **Wrapper Key** if the wrapper is behind a gateway
   that checks one. With an address set, **Automatic** mode uses it.
3. Choose a level in the plugin's **Audio Quality** setting.

| You have                                                           | Run                                                                                                                                                                                                                          |
| ------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [AMDL](https://github.com/AMDL-Web/apple-music-downloader) already | The wrapper AMDL runs (`amdl wrapper install`, or the desktop app's setup); its address is in AMDL's settings                                                                                                                |
| A Linux x86_64 computer or server                                  | [wrapper-manager](https://github.com/AMDL-Web/wrapper/tree/amdl/manager), natively or in Docker, on port 8080 by default                                                                                                     |
| macOS, Windows, Linux arm64, Synology…                             | wrapper-manager's [QEMU variant](https://github.com/AMDL-Web/wrapper/tree/amdl/manager#run-on-any-os-via-qemu-wrapper-manager-qemu), which needs hardware virtualization                                                     |
| Cloudflare                                                         | [Deploy it](https://github.com/AMDL-Web/wrapper/tree/amdl/cloudflare) to Cloudflare Containers (a Workers paid plan); put the `API_KEY` you set there in **Wrapper Key**. In mainland China, give the Worker your own domain |

- A wrapper-manager holds up to 10 accounts and picks the one for the song's country or region.
- Whoever reaches the wrapper's port can use your account: don't expose a wrapper to the internet without a key.
- The plugin's **Audio Quality** setting: **Hi-Res Lossless** (the default) plays each song at the best it has, up to
  24-bit/192 kHz; **Lossless** keeps to 24-bit/48 kHz; **Dolby Atmos (Headphones)** and **Dolby Atmos (Speakers)** are
  Apple's binaural and downmixed versions; **High Efficiency** is HE-AAC; **High Quality** is 256 kbps AAC, without a
  wrapper. An older **Lossless Quality** setting of `lossless` carries over as **Lossless**.
- `amhelper` plays each song at its own sample rate. On macOS, **Match Hardware Sample Rate** (on by default) also
  sets the output device to it, and puts it back on quitting.

<a id="ringo"></a>

## Compared with Ringo

[Ringo](https://github.com/LYJW131/ringo) is another project by the same author: a standalone Apple Music client
forked from MyGo Music, with this plugin's Apple Music code rewritten in Go and built into it.

Both ask Apple for the same things, and decrypt, play and run the wrapper with the same code, from
[amcore-go](https://github.com/AMDL-Web/amcore-go). They differ in one way: the plugin can only hand MyGo Music data through its plugin
interface, while Ringo can change the app itself.

Each row below is one feature. ✅ is there, ❌ isn't, and "Partly" says what's short. The last column is why the
plugin lacks it, by the name of the entry under [What the plugin can't do](#limits).

**Playing and quality**

| Feature                                       | MyGo Music + this plugin                               | Ringo                                                  | Why the plugin lacks it |
| --------------------------------------------- | ------------------------------------------------------ | ------------------------------------------------------ | ----------------------- |
| 256 kbps AAC                                  | ✅                                                     | ✅                                                     |                         |
| Lossless and Hi-Res Lossless (with a wrapper) | ✅ two levels, chosen in the plugin's settings         | ✅ two levels                                          |                         |
| High Efficiency (HE-AAC, 64 kbps)             | ✅                                                     | ✅                                                     |                         |
| Dolby Atmos for headphones or speakers        | ✅                                                     | ✅                                                     |                         |
| Songs you uploaded                            | ✅                                                     | ✅                                                     |                         |
| Sound Check                                   | ✅                                                     | ✅                                                     |                         |
| The quality playing, in the player bar        | ❌                                                     | ✅                                                     | Showing the quality     |
| Output at the song's own sample rate          | ✅ and on macOS the output device can be set to it too | ✅ and on macOS the output device can be set to it too |                         |
| Autoplay (similar songs once the queue ends)  | ❌                                                     | ✅                                                     | Autoplay                |

**Listening history** (with Use Listening History on)

| Feature                                      | MyGo Music + this plugin                  | Ringo                   | Why the plugin lacks it |
| -------------------------------------------- | ----------------------------------------- | ----------------------- | ----------------------- |
| A song starting                              | ✅                                        | ✅                      |                         |
| Pausing, resuming, seeking, ending, quitting | ✅ at the real position                   | ✅ at the real position |                         |
| The album or playlist a song plays from      | Partly: guessed from the page last opened | ✅                      | Where a song plays from |

**Pages**

| Feature                                                    | MyGo Music + this plugin | Ringo | Why the plugin lacks it    |
| ---------------------------------------------------------- | ------------------------ | ----- | -------------------------- |
| Home, charts, albums, artists, playlists, stations, search | ✅                       | ✅    |                            |
| Layouts such as 3:4 cards and large pictures               | ❌                       | ✅    | Layouts and motion artwork |
| Motion artwork                                             | ❌                       | ✅    | Layouts and motion artwork |
| An album's sections below it, record label pages           | ❌                       | ✅    | Layouts and motion artwork |

**Library**

| Feature                                                                        | MyGo Music + this plugin        | Ringo | Why the plugin lacks it               |
| ------------------------------------------------------------------------------ | ------------------------------- | ----- | ------------------------------------- |
| Favorite Songs, albums, playlists, recently added                              | ✅                              | ✅    |                                       |
| Creating, renaming and deleting playlists                                      | ✅                              | ✅    |                                       |
| Adding songs to a playlist, removing and reordering them                       | ✅                              | ✅    |                                       |
| Adding albums and playlists to the library, and removing them                  | ✅                              | ✅    |                                       |
| Adding one song to the library                                                 | Partly: added as it's favorited | ✅    | What's in the library                 |
| Whether each song is in the library                                            | ❌                              | ✅    | What's in the library                 |
| Sorting and finding albums and songs                                           | ❌                              | ✅    | It hands over data, and draws nothing |
| Pinned items: shown in the sidebar, pinned, unpinned and reordered by dragging | ❌                              | ✅    | It hands over data, and draws nothing |

**Accounts, lyrics, interface**

| Feature                                                                 | MyGo Music + this plugin                                             | Ringo                                   | Why the plugin lacks it               |
| ----------------------------------------------------------------------- | -------------------------------------------------------------------- | --------------------------------------- | ------------------------------------- |
| Signing in on the web, with a token, or as an account the wrapper holds | ✅                                                                   | ✅                                      |                                       |
| The built-in local wrapper (macOS on Apple silicon)                     | ✅                                                                   | ✅                                      |                                       |
| Several accounts                                                        | Partly: one at a time, switched by an Apple ID typed in the settings | ✅ switched with a click                | Settings have no lists                |
| Lyrics word by word, translations                                       | ✅                                                                   | ✅                                      |                                       |
| Lyrics without any timing                                               | Partly: shown, but staying on the last line                          | ✅ readable from the top                | Lyrics                                |
| Interface and wording                                                   | MyGo Music's own                                                     | Laid out as Apple Music's, in its words | It hands over data, and draws nothing |

<a id="limits"></a>

### What the plugin can't do

MyGo Music is a player for many sources, and its plugin interface asks a source for songs, pages and audio. These aren't
things the plugin left out, but things the interface doesn't give it yet:

- **Where a song plays from**: MyGo Music asks the plugin to play a song by its ID only, without saying which album or
  playlist it's played from. The plugin takes the album or playlist page last opened that has the song as where it's
  played from; played afterwards from somewhere that doesn't say, such as a search or an artist's page, it's counted
  to that album or playlist. Pausing, seeking and playing out are known to the plugin's own player, and reported at
  the real position.
- **Layouts and motion artwork**: a page's sections have no layout of their own, MyGo Music lays them out by what they
  hold; albums and playlists have no field for a video cover, and an album has nowhere for sections besides its songs.
- **What's in the library**: a song has no field saying whether it's in the library, and there's no call to add one
  song to it (only to save albums and playlists), so favoriting a song also adds it to the library.
- **Settings have no lists**: from MyGo Music 0.1.23 a setting can be a switch or a menu (the lossless levels are
  one), but a menu's choices are written into the plugin ahead of time: there is no list that could show the accounts
  a wrapper holds, so switching accounts still means typing an Apple ID.
- **Showing the quality**: MyGo Music's remote playback state has no sample rate or bit depth to say, and there's
  nowhere in the interface to show a quality.
- **Lyrics**: of lyrics without any timing, MyGo Music drops LRC lines without a time, and lines all at 0 stay on the
  last one.
- **Autoplay**: once the queue ends, the app asks the plugin for nothing more (only stations do), so there's no
  Autoplay.

Others come from what a plugin is:

- **It hands over data, and draws nothing**: how a page looks, where its buttons are and the words on them are MyGo
  Music's; the plugin only names what it hands over (from MyGo Music 0.1.24 that includes the titles of the Favorite Songs
  and Library Albums pages), not words like "Save" or "Like" on buttons and notices, and is asked for a page only as it's opened.
- **Where it runs**: in MyGo Music's JavaScript runtime, 30 seconds a call at most, in at most 256 MB, without Node's
  APIs. Decrypting, fetching and playing songs is done in `amhelper`, which comes with the plugin.
- **The helper needs allowing**: `amhelper` is a program of its own, which you allow the plugin to start in its
  settings. On a platform it doesn't come for, such as Windows on arm64, nothing plays.

## Keeping up with MyGo Music

When MyGo Music releases, an automated check looks at what the release means for this plugin: Claude reads the
upstream changes, runs tests, and posts its verdict (nothing to do, optional, needed, or broken) on the
[tracking issue](https://github.com/LYJW131/mygo-music-apple-music/issues/2). It also looks for anything in
[What the plugin can't do](#limits) that the release's plugin interface now gives, and makes that feature, in a draft
pull request apart from any fix, with this list changed to match. What needs changing is followed up in a new plugin
release, which MyGo offers you as an update.

## Privacy

- The media-user-token is kept **unencrypted** in the plugin's data and only sent to Apple. Signing out forgets it on
  this machine only. One given in the settings is kept unencrypted in the plugin's settings too, and one from the
  wrapper, which `amhelper` fetches, in the plugin's data.
- With **Use Listening History** on (the default), the plugin tells Apple
  (`universal-activity-service.itunes.apple.com`) as each song starts which song it is, how long it is, how long the
  one before played and the album or playlist it's guessed to play from, as the web player at music.apple.com does.
- The wrapper key is kept in the plugin's settings and only sent to the wrapper address set. `amhelper` listens on this
  machine only, under a random path, and keeps the keys, stream information and songs played in the plugin's data
  (up to 2 GB of songs, least recently played dropped first), and the last 20 songs you uploaded that played.

## License

[AGPL-3.0](LICENSE). Lossless builds on [apple-music-downloader](https://github.com/AMDL-Web/apple-music-downloader),
[wrapper](https://github.com/WorldObservationLog/wrapper) and [Temari](https://github.com/WorldObservationLog/Temari).
For personal listening with an Apple Music subscription; not affiliated with Apple. It uses the music.apple.com web
player's API and may stop working when that changes.
