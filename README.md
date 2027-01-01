# YouTube Metadata for Silo

A [Silo](https://github.com/Silo-Server/silo-server) metadata provider plugin
that shows downloaded YouTube channels and playlists as TV series, in the way
the [Sportarr plugin](https://github.com/Silo-Server/silo-plugin-metadata-sportarr)
shows sports leagues:

| YouTube | Silo |
|---|---|
| Channel (or playlist) | Series |
| Year with uploads | Season (`2024`) |
| Video | Episode `MMDDxx`, dated by its upload |

A video kept on its own, in a movie library, is a movie: see
[Single videos as movies](#single-videos-as-movies).

Titles, descriptions, durations and thumbnails come from the [YouTube Data
API v3](https://developers.google.com/youtube/v3). The series poster is the
channel's avatar, which is each season's poster too, and its banner is the
series' banner art, which only apps that use Silo's Jellyfin API draw; a
backdrop (the channel banner or newest thumbnail) is optional.

![A channel as a series in Silo: its avatar as the poster, its description, and its videos as dated episodes with their thumbnails](docs/series-view.png)

A channel in Silo, with **Seasons** set to **One season**. The picture is a
mock-up: the channel, its videos and the artwork are made up
([its source](docs/series-view.html)).

## How files are matched

The default numbering and folder tags follow ZeroQI's
[Absolute Series Scanner](https://github.com/ZeroQI/Absolute-Series-Scanner)
and [YouTube-Agent](https://github.com/ZeroQI/YouTube-Agent.bundle) for Plex.
For files like `s2016e031399 - Title.mp4`, see [Pinchflat](#pinchflat).

**The series.** Silo searches the provider with the series title it reads from
the folder name. The plugin looks for, in order:

1. a playlist ID in a tag: `[youtube-PLxxxx]`, `[PLxxxx]`, or a `list=` URL;
2. a channel ID: `[youtube-UCxxxx]`, `[youtube2-UCxxxx]`, `{youtube-UCxxxx}`,
   `[UCxxxx]`, or a `/channel/UCxxxx` URL, so
   `BrainBreakLand [UCA94TZluH5eQtkQpaCZQfRw]` and
   `Brain Break Land [youtube-UCA94TZluH5eQtkQpaCZQfRw]` both work;
3. an `@handle`: alone, in a `youtube.com/@handle` URL, or in a tag,
   `Danny Go [@dannygo]`. A word after an `@` elsewhere in a name is not
   taken for one;
4. otherwise a YouTube channel search for the folder name without its
   bracketed tags (one search call), offering the top five channels.

In any tag `yt-` can stand for `youtube-`, and the brackets can be square,
curly or round: `{yt-UCxxxx}` and `[yt-PLxxxx]` work too.

Silo turns underscores in a folder name into spaces before it searches, so a
channel ID such as `UC8WBLj_aquoUjJkXPXMC5aA` arrives as
`UC8WBLj aquoUjJkXPXMC5aA`. The plugin rebuilds the IDs a bracketed tag can
have held and looks them up in one call (1 quota unit), so an ID with
underscores in a tag still matches.

Silo checks a provider's answer against the folder title before accepting it,
and a lone answer needs more than a YouTube channel can score (no TMDB, TVDB
or IMDb ID, no second provider, no year in the folder name). So when the
folder names a channel outright, the plugin returns the folder title as an
alias of the channel, and the channel's uploads playlist ("Uploads from
...") as a second candidate; the channel then wins clearly. If a channel
stays unmatched, use **Match** on it and pick the channel (the uploads
playlist lists the same videos and works too).

A playlist folder such as `BattleBots [PLrpqCP1_qdKhShZPqyWk9xJp0HIqRKc-t]`
works the same way: the playlist comes back with the folder title as an alias,
and its owner's uploads playlist as the weaker second candidate.

A folder named exactly after the channel (`Brain Break Land`) usually matches
by search. Put the channel ID in the name when a search picks the wrong
channel, or use Silo's **Match** with the channel URL or `@handle`. The URL
of any video on the channel works in **Match** too
(`https://www.youtube.com/watch?v=0bNNs5GTru0`): the plugin looks the video
up (1 quota unit) and offers its channel.

Unlike Absolute Series Scanner, Silo does not read a `youtube.id` file: it
passes plugins the folder name only.

**The episodes.** By default, each year with uploads is a season. A video's
episode number is `MMDDxx`, its month, day and place among that day's uploads
starting at `01`.
January 2nd's first upload is `S2024E10201`, its second `S2024E10202`. New
uploads never renumber older episodes. A video that is deleted or made
private does, a little: the later uploads of its own day each move up one
number, and whatever Silo keeps against an episode's number then sits on
the next video. The numbers only put the videos in order, so the plugin asks
Silo's clients to label each episode with its upload date instead. Both
the season listing and a direct episode lookup use **Upload date time zone**.

With **Seasons** set to **One season**, every video is in season 1 and the
year leads the number instead: `S1E2024010201`. Changing the setting
renumbers every episode, so choose it before a channel has watch history,
then refresh the channels' metadata.

Both orders use `01` through `99` for the first 99 uploads on a date.
The 100th gets `00` so the first 99 keep their numbers. It sorts first
by episode number. Later uploads that day are omitted and logged.

**Seasons** applies to all channels and playlists served by this plugin.
The plugin also exposes all three orders to Silo through its episode order
API. When Silo requests another order, each episode also carries its
default season and episode number if it has a place in that order.

Silo can link a file to an episode by the **date in its name**. Name files with
their upload date, for example TubeSync's
`{yyyy_mm_dd} - {title_full} [{key}].{ext}` or yt-dlp's
`%(upload_date>%Y-%m-%d)s - %(title)s [%(id)s].%(ext)s`:

```
YouTube/
  Brain Break Land/
    2024-01-02 - Mario's Winter Run [0bNNs5GTru0].mkv
    2024-01-02 - Second Run Of The Day [xxxxxxxxxxx].mkv
  Some Playlist [youtube-PL22J3VaeABQD_IZs7y60I3lUrrFTzkpat]/
    2023-05-06 - First Video [yyyyyyyyyyy].mkv
```

A day with one upload needs nothing more. Two uploads on the same day are
told apart by the title in the file name, which Silo compares with the
episodes' titles, and that has limits the plugin cannot lift:

- two videos of one day with the **same title**, as a Short and the full
  video often have, cannot be told apart, and neither file is linked;
- Silo reads a file's title only as far as the first `[` or `{`, or a
  release term such as `1080p`, `HDR` or `x264`. A video called
  `Marble Race [Race 1 - 3]` is read as `Marble Race`, which is no
  episode's title, so on a day with a second upload its file is not linked.

Silo's log names such files in `skipped ambiguous air-date episode links`.
Season folders are optional.

The video ID in a file's name can be in square or curly brackets, alone or
after `youtube-` or `yt-`: `[jiejNAUwcQ8]`, `{jiejNAUwcQ8}`,
`{youtube-jiejNAUwcQ8}`, `{yt-jiejNAUwcQ8}`. The folder's tag takes the same
forms, so all of these work:

```
engineerguyvideo {youtube-UC2bkHVIDjXS7sgrgjFtzOXQ}/2011-03-17 - LCD Monitor Teardown {youtube-jiejNAUwcQ8}.mkv
engineerguyvideo {yt-UC2bkHVIDjXS7sgrgjFtzOXQ}/2011-03-17 - LCD Monitor Teardown {yt-jiejNAUwcQ8}.mkv
engineerguyvideo {UC2bkHVIDjXS7sgrgjFtzOXQ}/2011-03-17 - LCD Monitor Teardown {jiejNAUwcQ8}.mkv
engineerguyvideo [UC2bkHVIDjXS7sgrgjFtzOXQ]/2011-03-17 - LCD Monitor Teardown [jiejNAUwcQ8].mkv
engineerguyvideo [youtube-UC2bkHVIDjXS7sgrgjFtzOXQ]/2011-03-17 - LCD Monitor Teardown [youtube-jiejNAUwcQ8].mkv
```

Dates are compared in UTC, as yt-dlp and TubeSync write them. If your
downloader dates files in local time, set **Upload date time zone** to match;
otherwise a video uploaded near midnight links to no episode.

## Pinchflat

For [Pinchflat's Media Center preset](https://github.com/kieraneglin/pinchflat)
with `{{ season_by_year__episode_by_date_and_index }}`, keep the existing
files and season folders.

1. Use a Silo build that includes [support for six-digit episode numbers](https://github.com/Silo-Server/silo-server/pull/7589).
   Silo 0.24.3 and earlier don't have it. They ignore the whole episode
   number, even with a leading zero.
2. In **Admin > Plugins > YouTube Metadata**, set **Seasons** to **Pinchflat**
   and save. This changes numbering across the plugin and can affect watch
   history. Leave **Upload date time zone** at UTC for the standard preset.
3. Leave **Download NFO data** on in Pinchflat for the most reliable matches.
   The plugin reads the episode `.nfo` beside each video directly. You can
   leave Silo's **NFO Files** provider off.
4. Run a **complete metadata refresh** of the YouTube library. A scan or
   quick refresh can leave existing files unlinked. Check that a file opens
   under its YouTube title. A title like `Episode 22399` can be a placeholder
   Silo created when no provider episode matched.

The year is the season. The six digits after `e` give the month, day and a
two-digit index. Pinchflat [assigns the index when it discovers each video](https://github.com/kieraneglin/pinchflat/blob/67d8bd5598f4461c5435bcc66fc8d02b00c607cb/lib/pinchflat/media/media_item.ex#L167-L185).
An earlier upload can have a higher index if Pinchflat saw it first.

```
Channel Name/
  Season 2007/s2007e022399 - Only upload that day.mp4
  Season 2016/s2016e031398 - Reddit AMA.mp4
  Season 2016/s2016e031398 - Reddit AMA.nfo
  Season 2016/s2016e031399 - Croque Madame.mp4
  Season 2016/s2016e031399 - Croque Madame.nfo
```

The plugin numbers the videos in the following order.

1. **YouTube ID.** A matching [Pinchflat NFO](https://github.com/kieraneglin/pinchflat/blob/67d8bd5598f4461c5435bcc66fc8d02b00c607cb/lib/pinchflat/metadata/nfo_builder.ex#L49-L60)
   reserves the file's number for its video, even if the title changed, the
   video disappeared from YouTube, or YouTube gives it another date, as it
   can for a premiere or a stream. A file dated in another year counts
   toward that year's season. The episode keeps its publication date.
2. **Filename title.** If there's no usable ID, a title that uniquely
   identifies one upload that day gets the file's number. The comparison
   ignores case, punctuation and spaces.
3. **YouTube listing.** Remaining channel uploads take unused numbers from
   `99` down, newest first. A channel's uploads playlist works the same way.
   Other playlists take unused numbers from `00` up in playlist order.
   The two-digit index allows up to 100 numbers per day. The plugin checks
   all uploads for file matches before filling the remaining numbers.

The plugin checks IDs across all folders before matching titles. Different
folders can supply different episodes on the same date. When two folders
have equally strong but conflicting matches, the first folder Silo named
wins. Duplicate copies of one video keep all their identified numbers
reserved, though only one copy gets an episode.

Silo sends the path of one file with a series refresh. From it the plugin
finds the series folder, and reads the videos and NFOs in that folder and in
its `Season YYYY` folders. It keeps the folder's path in Silo's plugin state,
because a refresh of a single season or episode sends no path. Until Silo has
sent a path for a series, only the listing is available.

If a known folder is offline or Silo can't save a folder path, the plugin
returns a retryable error. Silo keeps existing episodes. Restore access and
refresh the series to retry. After renaming a folder, refresh the series
while the plugin is still running. It replaces the old path only if it can
verify that the new path is the same directory. After a restart it may need
the original path restored to distinguish a move from an offline library.

Check same-day uploads with identical titles or missing NFOs, since YouTube's
order can differ from Pinchflat's. After adding or correcting NFOs, refresh
the series again. The plugin rereads an NFO when its size or modification
time changes, or after 24 hours if both stayed the same.

For date and title matching, including on older Silo builds, use the default
**One season per year** setting and this Pinchflat output template. Existing
files need matching names too.

```
/shows/{{ source_custom_name }}/Season {{ upload_year }}/{{ upload_yyyy_mm_dd }} - {{ title }} [{{ id }}].{{ ext }}
```

## Episode descriptions

Silo learns about every upload of a channel, the ones you have not
downloaded too: those are episodes without a file.

**Episode descriptions** is how much of a video's description an episode
carries: all of it, or its first 2,000, 1,000, 500 or 250 characters. A
YouTube description runs to 5,000, much of it links and hashtags, and Silo
is sent every episode of a season each time it scans the folder; with one
season that is the whole channel, 15 MB for a channel of 6,000 videos with
long descriptions. A shortened description ends at a paragraph, a line or a
sentence where it can, and otherwise at a word, with an ellipsis. A movie
keeps its whole description.

## Keywords

A channel's keywords, the ones its owner gave YouTube's search, become the
series' keywords, which Silo puts in its search and smart collections. Most
of a channel's keywords are noise to a library, so the plugin keeps at most
the first 10 that are left once it drops the channel's own name and any
keyword it holds, words such as `youtube`, `video`, `subscribe` and
`shorts`, hashtags, links, @handles, numbers, a keyword of fewer than 3 or
more than 30 characters or more than 3 words, and repeats. A playlist has
none.

## Content ratings

YouTube rates nothing the way TV and film are rated. What it has is a
channel's or video's audience, **made for kids** or not, which the owner
sets (or YouTube does), and an age restriction on some videos. The plugin
turns that into a US TV rating:

| YouTube says | Rating |
|---|---|
| The channel, or a single video, is made for kids | `TV-Y` |
| A single video is shown only to signed-in adults | `TV-MA` |
| Anything else | **Rating when not made for kids**: none by default |

A playlist takes its channel's audience (1 quota unit the first time). The
rating matters to profiles with a rating limit, such as a child's: Silo
hides a title with no rating from them unless unrated titles are allowed
for every library. Many family channels are not marked made for kids, so to
show them to a child either give everything else a rating here, such as
`TV-G`, or give the one channel a rating of its own with `<mpaa>` in a
`tvshow.nfo` in its folder (and the library's **NFO Files** provider above
YouTube): Silo takes the NFO's rating first. A rating takes effect as each
channel is next refreshed.

## Single videos as movies

A channel folder suits a channel you follow: Silo lists every upload, the
ones you have not downloaded too. For one video on its own (a talk, a
concert, a documentary) use a movie library instead. There the video is a
movie: its title, description, runtime and upload date, its thumbnail as
the poster and its channel as the studio.

The plugin finds a movie by the **video ID in its file name**, never by
title, and Silo accepts the match by itself when the name also has the
**upload year** in parentheses:

```
Videos/
  Mario's Winter Run [0bNNs5GTru0] (2024).mkv
  [dQw4w9WgXcQ] (2009) Never Gonna Give You Up (4K Remaster).mkv
```

| Name | yt-dlp output template |
|---|---|
| `Title [ID] (year)` | `%(title)s [%(id)s] (%(upload_date>%Y)s).%(ext)s` |
| `[ID] (year) Title` | `[%(id)s] (%(upload_date>%Y)s) %(title)s.%(ext)s` |

The second form always works: Silo reads a movie's title up to the year, so
the title is the ID and nothing after it matters. The first reads better
and works unless the video's own title holds a year in brackets (`(1987)`)
or a release term such as `4K`, `HDR`, `1080p` or `x264`: Silo ends the
title there, and the ID after it never reaches the plugin.

The ID may also be written `{ID}`, `[youtube-ID]`, `{youtube-ID}` or
`{yt-ID}`. A
file can sit in a folder of the same name or straight in the library. What
does not work, because Silo passes plugins the title it reads and nothing
else:

- the ID after the year: `Title (2024) [ID].mkv`;
- the ID on the folder only, `Title {youtube-ID}/Title.mkv`: Silo takes the
  title from the file.

Silo turns underscores in a name into spaces here too. The plugin rebuilds
the IDs the tag can have held and asks YouTube which exists, in the same
call (1 quota unit).

**The year.** Silo accepts a lone answer only with more points than an ID
and a title give; a year that agrees supplies them. The year is the
upload's, and one or two years off still matches. With no year in the name,
or one further off (a 1964 film uploaded in 2015 and named `(1964)`), the
file stays unmatched: use **Match** on it, where the plugin offers the
video, or paste the video's URL there.

**Backdrop** set to the newest video's thumbnail gives a movie its own
thumbnail as background art; the channel banner costs one more unit per
channel.

## IMDb IDs

YouTube has no IMDb IDs, but some channels are shows that IMDb lists, and
other plugins (ratings, watch sync) find an entry by its IMDb ID. The plugin
looks none up. You say which IMDb title a channel is, in one of two places
Silo reads itself:

**A tag in the name.** Put `{imdb-tt…}` beside the YouTube ID:

```
YouTube/
  Death Battle {yt-UCB9_VH_CNbbH4GfKu8qh63w} {imdb-tt4031218}/
Videos/
  Fan Film {imdb-tt1234567} [dQw4w9WgXcQ] (2009).mkv
  Another Fan Film {yt-dQw4w9WgXcQ} {imdb-tt7654321}/Another Fan Film.mkv
```

**A `tvshow.nfo` in the folder**, with `<uniqueid type="imdb">tt…</uniqueid>`
and the library's **NFO Files** provider enabled above YouTube. It does the
tag's job without renaming the folder, and a downloader can write it.

Either way Silo sends the ID with its search and then accepts only an answer
that carries it. The plugin gives it to the channel, playlist or video the
name identifies by ID, handle or URL, so the entry holds both IDs, and the
match needs no year. A name with an IMDb ID and nothing that identifies the
channel or video is not matched: a search by title cannot say which result
the IMDb ID belongs to.

On a movie's **folder**, an imdb tag makes Silo take the title from the
folder, not the file. The YouTube ID then goes on the folder too, before any
year, as in the third example.

### Only the channel's own title

To Silo an IMDb ID says **which title a folder is**, and it keeps one entry
per ID. Give a channel the ID of a title you also have, such as BattleBots'
channel beside the BattleBots TV show, and Silo treats the two as one:

- when it matches the folder (a new folder, or a complete refresh of an
  entry), it attaches the folder's files to the entry that holds the ID.
  They are moved back with **Split Versions** on that entry;
- when it refreshes an entry it has matched, it refuses the refresh and says
  `refusing to merge matched items` in its log.

So tag a channel only when the IMDb title is the channel itself, a show made
for YouTube. The official channel of a TV show is not the show.

Builds made between 0.3.0 and 0.4.0 could look IDs up on Wikidata and OMDb. Both
mostly answer with a TV show's ID for its official channel, and that is how
the BattleBots case above happened, so the lookups are gone. An entry keeps
the IMDb ID it has; a wrong one is changed in Silo.

## Setup

1. Create a YouTube Data API v3 key: Google Cloud console, a project, **APIs &
   Services > Library > YouTube Data API v3 > Enable**, then **Credentials >
   Create credentials > API key**. Restricting it to the YouTube Data API is
   a good idea.
2. Install the plugin: download the binary for your server's platform from the
   [releases](../../releases) (`plugin-linux-amd64` for most servers) and
   upload it under **Admin > Plugins**. Each release binary carries a signed
   build provenance attestation; to check that a download was built by this
   repository's release workflow:
   `gh attestation verify plugin-linux-amd64 --repo Collisionc/silo-plugin-metadata-youtube`.
   To build it yourself, see [Building from source](#building-from-source).
3. Under the plugin's settings, enter the API key. **Seasons** chooses a
   season per year, one season or [Pinchflat](#pinchflat).
   **Backdrop** chooses the series background
   art: none (the default, as banners and thumbnails carry lettering that
   makes the description hard to read), the channel banner, or the newest
   video's thumbnail. **Episode descriptions** shortens what each episode
   carries ([Episode descriptions](#episode-descriptions)). **Rating when
   not made for kids** rates the channels and videos YouTube does not mark
   made for kids ([Content ratings](#content-ratings)).
   **Check Connection** tries the key
   with one call (1 quota unit) and says what to fix if YouTube refuses it.
4. Keep the channels in a TV library of their own, and in that library
   enable **YouTube** as the only series metadata provider: turn TVDB and TMDB
   off there. The plugin installs disabled, so other libraries are not
   affected. Putting YouTube first in the chain is not enough: Silo's
   automatic matching sets aside every candidate without a TVDB, TMDB or IMDb
   ID as soon as any provider returns one, so a TV show that shares a
   channel's name would win, or leave the channel unmatched. A library that
   TVDB or TMDB matched before keeps what they gave it: a series with a
   TVDB ID still has TVDB's episodes beside YouTube's, and Silo links a
   dated file to the TVDB episode first. Such a series shows two sets of
   episodes until its TVDB and TMDB IDs are removed in Silo.
5. For [single videos](#single-videos-as-movies), make a movie library of
   their own the same way, with **YouTube** as its only movie metadata
   provider.
6. Scan the library.

## Quota

[YouTube's default daily limits](https://developers.google.com/youtube/data/determine_quota_cost)
give a project 100 searches and a separate 10,000 units for the other API
calls this plugin makes. Each search uses one search call. Each other
request costs one unit for up to 50 results. Refreshing a channel of 1,000
videos costs about 40 units, 20 to list it and 20 for video details.

The plugin keeps video details for a day. After an hour it checks a listing's
first page for one unit. A change in the total size, IDs, order, titles,
publication times or visibility triggers a full refresh. Otherwise it checks
again in an hour and fetches the whole listing at least once a day while
in use. A missing ordinary playlist returns an error. A channel with no
uploads can return an empty listing. Silo stops an idle plugin after 30
minutes, and the next scan lists the channel anew.

A channel search happens only for a folder whose name holds no channel or
playlist ID or @handle, and Silo repeats it on every scan of that folder
until it is matched. Concurrent searches for the same title share one
request. The plugin keeps successful results, including empty ones, for an
hour. A folder scanned continuously costs about 24 searches a day while
the plugin stays running. Putting the ID in the folder name
(`[youtube-UC...]`) avoids searches altogether.

A movie costs 1 unit when Silo looks it up, and its details are then kept
for a day. There is no search by title for movies. A name whose
bracketed tag is not a video's ID (an 11-letter word such as
`[Compilation]` looks like one) costs 1 unit an hour while Silo keeps
scanning it.

When a daily limit is reached, affected calls can return `quotaExceeded`
until midnight Pacific time. The plugin tells Silo the
failure is temporary, as it does when YouTube cannot be reached, so Silo
keeps retrying an unmatched folder (waiting longer each time, up to a day)
rather than giving up on it. A missing or rejected key is reported as a
settings problem; changing the settings makes Silo try again.

Silo waits 30 seconds for each answer, and listing a channel of several
thousand videos takes longer. The listing then carries on in the background
and Silo's next try finds it ready, without listing the channel again. An
episode list that runs out of time comes back with each video's title and
upload date, which is enough to link the files; descriptions, durations and
thumbnails fetched meanwhile arrive with the next refresh.

## What it logs

The plugin writes its log lines as hclog JSON on stderr. Silo's plugin host
passes such a line on to Silo's log at the level it names; a line in any
other form is shown at debug level only, which Silo's log does not keep.

- `youtube: started`, with the version, each time Silo starts the plugin
  (Silo stops an idle plugin after 30 minutes).
- `youtube: a lookup as Silo sent it`, or as a warning
  `youtube: a lookup that found nothing, as Silo sent it`: the first two
  lookups of each shape - which call, and which IDs and file path it carried -
  while the plugin runs, with their values. Silo itself says only
  `no metadata found from any provider` when a refresh fails; this shows what
  the refresh sent.
- `youtube: a lookup that failed, as Silo sent it`, a warning: the same for a
  lookup that ended in an error, with the `error` and the gRPC `code` Silo was
  answered with. The first two of each kind of failure are logged.
- `youtube: what Silo asked in 5 minutes`: the lookups of a busy spell,
  counted by call and outcome, a failure by its kind
  (`GetEpisodes:error(ResourceExhausted)=3` is three refused for quota).
  Each tally separates general `quota_units` from `search_calls` and shows
  both in `quota_by_call` (`playlistItems=120 search=1 videos=118`).
  The running totals are `quota_units_since_start` and `search_calls_since_start`.
  The Google Cloud console shows usage across the whole project.
- `youtube: episodes went back without their descriptions, runtimes and
  thumbnails`, a warning: Silo's 30 seconds ran out while a large channel's
  video details were being fetched. The episodes went back with titles and
  dates, which links the files; a later refresh has the rest.
- `youtube: a listing was cut short`, a warning: a playlist has more than
  25,000 videos. Those past the limit have no episode.
- `youtube: NFO files could not be read`, a warning: how many of a
  [Pinchflat](#pinchflat) folder's NFOs, and the first error. Their videos are
  matched by title instead.
- `saving series folders` means Silo couldn't save the Pinchflat series'
  paths. The lookup fails and the next lookup retries the save.
- `all two-digit numbers for their date are taken` reports how many uploads
  couldn't be numbered without reusing a number.

## Building from source

You need only [Go](https://go.dev/dl/), version 1.26 or newer. You can build
on Windows, macOS or Linux, whatever your Silo server runs on: Go builds for
another platform as readily as for its own.

1. **Install Go.** Download the installer for the computer you are building
   on from [go.dev/dl](https://go.dev/dl/) and run it. Then open a new
   terminal (PowerShell on Windows) and check it:

   ```sh
   go version
   ```

   It should print `go version go1.26` or later.

2. **Get the source.** On the
   [repository's GitHub page](https://github.com/Collisionc/silo-plugin-metadata-youtube)
   choose **Code > Download ZIP**, extract it, and open a terminal in the
   extracted folder. Or, if you have [Git](https://git-scm.com/downloads):

   ```sh
   git clone https://github.com/Collisionc/silo-plugin-metadata-youtube.git
   cd silo-plugin-metadata-youtube
   ```

3. **Pick your server's platform.** This is where Silo runs, not where you
   build:

   | Silo server | `GOOS` | `GOARCH` |
   | --- | --- | --- |
   | Linux on Intel or AMD (most servers) | `linux` | `amd64` |
   | Linux on 64-bit ARM, such as a Raspberry Pi 4 or 5 with a 64-bit OS | `linux` | `arm64` |
   | macOS on Apple silicon | `darwin` | `arm64` |

   Silo in Docker counts as Linux, on the host's processor.

4. **Build.** These commands build for `linux` and `amd64`. For another
   platform, change the two values and the file name to match, for example
   `dist/plugin-linux-arm64`.

   macOS or Linux:

   ```sh
   GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/plugin-linux-amd64 .
   ```

   Windows (PowerShell):

   ```powershell
   $env:GOOS = 'linux'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
   go build -trimpath -ldflags="-s -w" -o dist/plugin-linux-amd64 .
   ```

   The first build downloads the plugin's dependencies, so it needs an
   internet connection. On Windows, close the PowerShell window afterwards:
   the three settings last as long as it stays open, and would apply to any
   later `go` command in it.

5. **Install it.** The plugin is the single file `dist/plugin-linux-amd64`.
   Upload it under **Admin > Plugins** and carry on from step 3 of
   [Setup](#setup).

With `make` and a POSIX shell, `make build-all` builds all three platforms at
once.

## Development

```sh
go test ./...
make build-all
# Against the real API, one search and about 15 general units
YOUTUBE_API_KEY=... go test -run TestLive -v ./provider/
```

The SDK, `github.com/Silo-Server/silo-plugin-sdk`, is pinned to the version
the targeted Silo build uses (v0.35.0). Use a local `go.work` for SDK
development; never commit a filesystem `replace`.

Pushing a `v*` tag builds the binaries and publishes a GitHub release.

## Notes

- Shorts and past live streams are uploads like any other and become episodes.
- Private and deleted videos are left out; a video deleted after its listing
  keeps the title it was listed with.
- The API can list a thumbnail size that `i.ytimg.com` answers 404 for. Each
  video's largest size is checked with a HEAD request (no quota) as its
  details are fetched, and a missing one steps down: maxres, standard
  (`sddefault`), high (`hqdefault`), medium, default. A video with no
  thumbnail left, such as some live streams, gets no still.
- Please respect the [YouTube Terms of Service](https://www.youtube.com/t/terms).

## License

AGPL-3.0-or-later, like Silo's own plugins. See [LICENSE](LICENSE).
