# katalog-manager

Catalog-management API for the **zaentrum** platform — a Go + GraphQL service.
It owns the catalog write/admin surface (items, artwork, processing-step audit,
settings) and drives enrichment, scanning and packaging. A rewrite of the
former SAP CAP/Java service onto Go. Files enter the catalog through the
scanner and the neutral `POST /api/ingest`, and through nothing else; a
title's extras through `POST /api/extras` (GraphQL `addExtra`) and the
scanner's extras convention (see [Extras](#extras)).

## Architecture

The surface is split deliberately:

- **GraphQL** (`/query`) — the operator/UI read graph and mutations: catalog
  reads (`items`, `movies`, `series`, `episodes`, `albums`, `item` with nested
  facets + computed fields; an item's `people` are its credits, each a person
  in a role with its job, character, order and episode count, and its
  `originalBytes`, `packageBytes` and `hasOriginal` what it has on disk, see
  [What a title has on disk](#what-a-title-has-on-disk); its `episodeCount`
  and `trackCount` how many episodes a series or a season has and how many
  tracks a title has; its `catalogStatus`, a series' numbers and an episode's
  series and neighbours, see [The list of titles](#the-list-of-titles)),
  `searchItems`
  (a page of matches, and in `total` how many match in all), `catalogStats`
  (how many movies, series, episodes and people the catalog holds, counted
  rather than paged), `libraryStorage` (what the library takes on disk, see
  [What the library takes](#what-the-library-takes)), `scanJobs` (each with its `report`, see
  [Disc images](#disc-images)), `scans` and `scanFiles` (the scans of the
  libraries, and the files each lists, see [Scanning](#scanning)), `settings`, `deletedItems` (the deletion
  log, read-only), `people` and
  `person` (a person's TMDB details, locks and field origins, and their
  `credits`: every title that credits them, newest first, each with its role,
  job, character, order and episode count), `referenceSync`
  (the change-list refresh's cursors and last runs, read-only),
  `processingOverview` (every step's items by state, the failed steps with
  their last errors and their `year`, a movie's release year or the series'
  first air year, how the service retries, and the re-encode queue),
  `pipelineRules` and `libraryCompliance` (the rules the workers report, and
  the titles that break them, see [Library compliance](#library-compliance)),
  `retireRun` (the list of originals to retire begun last, see
  [Retiring the originals of a list](#retiring-the-originals-of-a-list)),
  `pictureAreas` (how far the titles' picture areas are, and the backfill;
  an item's `pictureArea` is its own, see [Picture areas](#picture-areas)),
  and the operator actions
  (`triggerScan`, `scanLibrary`/`scanLibraries`, `enrichOne`/`enrichPending`, `refreshPeople`, `packageItem`,
  `validateItem`, `retryStep`/`retryFailed` (see
  [The pipeline heals itself](#the-pipeline-heals-itself)), `reencodeItem`
  (see [Encoding a title again](#encoding-a-title-again)),
  `clearReencodeQueue` (see [The re-encode queue](#the-re-encode-queue)),
  `queueRework`, `queueReworkMatching` and `refreshCompliance` (see
  [Library compliance](#library-compliance)), `retireOriginals` and
  `stopRetireRun` (see
  [Retiring the originals of a list](#retiring-the-originals-of-a-list)),
  `replaceSource` (see [Replacing a title's file](#replacing-a-titles-file)),
  `backfillSourceProbes`, `backfillSourceSizes`, `backfillRatings` and `setMinAgeOverride` (see
  [Ratings](#ratings); an item's `ageRating` says what it is rated),
  `setTrackLanguage` and `backfillSourceTracks` (see
  [Track languages](#track-languages); an item's `tracks` are its source's
  audio and subtitle tracks with the language each plays as), `addExtra`,
  `removeExtra`, `packageExtra` and `packageExtras` (see [Extras](#extras);
  an item's `extras` are its trailers and other bonus material),
  `updateItemFields` (see [A title's fields](#a-titles-fields)), item +
  settings CRUD; `identify` re-matches a title (see
  [Identify](#identify)); a delete removes files from
  disk only when asked; a secret setting, such as an API key, is write-only:
  `setSecretSetting`/`clearSecretSetting`, and no field returns its value;
  `setSecretSetting` checks a TMDB token with TMDB's authentication endpoint
  first, for 4 seconds at most: a token TMDB refuses (401), or one with a
  control character in it, is not stored and the answer is an error with the
  code `SECRET_REFUSED`, one TMDB takes is
  stored `valid`, and one TMDB could not be asked about is stored all the
  same, `unchecked`, as the answer's `check` says).
  It is the catalog console's: every field is an administrator's (see
  [Who may do what](#who-may-do-what)). Schema-first via
  [graph-gophers/graphql-go](https://github.com/graph-gophers/graphql-go) — the
  SDL is `internal/graph/schema.graphql`; resolvers are plain Go methods.
- **REST** (`/api/*`) — everything that is byte-oriented or a machine contract,
  kept exactly compatible with the clients and workers that depend on it:
  - `GET /api/artwork/{id}/{kind}` — raw image bytes (bearer JWT **or** a
    `?stream=` HMAC token, verified byte-for-byte against chino-api's minter).
  - `GET /api/artwork/person/{personId}/profile` — a person's primary
    portrait, authorized and cached like a title's artwork, with an `ETag` of
    its sha256 (`If-None-Match` gets a 304); 404 when they have none.
  - `GET /api/artwork/collection/{id}/{kind}` — a collection's poster or
    backdrop (see [Collections](#collections)).
  - `GET /api/play/{itemId}` — HTTP byte-range streaming.
  - `GET /api/subtitles/...` — VTT/SRT→VTT/passthrough.
  - `GET /api/analyze/items/{id}`, `PUT /api/analyze/items/{id}/steps/{step}`,
    `PUT/DELETE /api/segments|chapters/items/{id}`, `GET
    /api/chapters/items/{id}`, `POST /api/chapters/claim`,
    `POST /api/items/{id}/packaging-complete` — the analyzer/packager worker
    protocol (a title's chapters and their reads: see
    [Chapters](#chapters)). The item record names the languages an admin set for the
    source's tracks and the subtitle files beside the source (see
    [Track languages](#track-languages)); packaging-complete replaces the
    package's subtitles, each with whether it is forced, keeps those files
    (the packager's rendition of one gets no row of its own), and records
    the source's tracks the manifest lists. The item record's `matchRevision`
    says which match its TMDB ids are of, an episode's its series'; left out
    of a title without one. A worker sends it back with the segments, and those
    of source `tidb` are left out where the title has another match by now
    (the answer counts them, `ofAnotherMatch`); of a worker that names none,
    where its `tidb` step began before the match was made. It sends it with the
    end of the `tidb` step too: of a match the title has no more, neither the
    marks nor that end, also one that found nothing, ends the step. It waits to
    be run once more, by the match the title has (the answer's `status` is
    `pending`); of a worker that names none the end is taken as it is.
  - `PUT /api/segments/items/{id}/byhand/{kind}` and `DELETE` of the same, for
    admins alone: what is set by hand of one kind of a title's marks, `kind`
    being `intro`, `recap`, `credits` or `preview`. `PUT` says the title has
    none of it ("no intro here"): its marks of the kind go, and a record says
    so, kept apart from the marks
    (`com_nalet_katalog_removedmarks`), so no reader of them sees it as a mark.
    `DELETE` gives the kind back to the analyzer: it clears the record and
    removes the marks of source `manual` of the kind; the analyzer's mark is
    there again with its next analysis, not before. Both answer
    `{"itemId", "kind", "removed"}`, the marks that went. While a kind has a
    mark set by hand or such a record, neither a `PUT` of segments by the
    workers' service account nor the chapters database adds a mark of it.
    While the record is there, a `PUT` of segments writes no mark of the kind,
    whoever sends it, save one of source `manual` sent by an admin, which
    takes the record's place; a set without the kind, and `DELETE` of the
    marks, leave the record. It stays through a new analysis, a retry, a
    series' reset and a replaced file, and goes with the title. The library's
    record and `db/export/library-export.sql` hold marks, not these records.
  - `POST /api/analyze/items/{id}/fail` — the analyzer gives up on a title:
    the title's `scan` step fails and its analysis steps that wait or run are
    skipped. The body, `{"reason", "reasonCode", "unstoredSteps"}`, may name the
    analysis steps that ran and whose segments are not stored: each fails, to be
    retried, in the same transaction and before the rest are skipped, but for
    one set waiting again meanwhile, which stays waiting. The answer then lists
    the failed ones in `unstoredSteps`; a name that is no analysis step is
    refused (400). `GET /api/analyze/items/{id}/steps` says
    `takesUnstoredSteps`, so the analyzer knows before it sends the list.
  - `PUT /api/analyze/rules/{worker}` — the transcoder and the packager
    report the rules they run with (see
    [Library compliance](#library-compliance)).
  - `GET /api/settings` — the settings that are no secret, for the workers:
    `{"<key>": {"valueText": "...", "valueType": "..."}}`. The packager reads
    its language whitelist from it (`packager.language_whitelist`, comma
    separated) and `packager.keep_original_if_single`, and the compliance
    check reads them as it does (see
    [Library compliance](#library-compliance)). A secret setting is left
    out, set or not.
  - `POST /api/ingest` — an addon hands a file on disk to the catalog, a
    title by its catalog ids or by its identity (see [Ingest](#ingest); a
    disc image is refused, 400: see [Disc images](#disc-images)).
  - `POST /api/extras` — a file taken in as a title's extra, and
    `GET /api/analyze/extras/{id}`, `PUT /api/analyze/extras/{id}/steps/{step}`,
    `POST /api/extras/{id}/packaging-complete` — an extra's worker protocol
    (see [Extras](#extras)).
  - `POST /api/items/{id}/package` — an admin's packaging action, as
    chino-api's admin route forwards it with the admin's token: what
    GraphQL's `packageItem` does, answered as the CAP service did
    (`{status, alreadyActive, message}`, a series'
    `{episodesEnqueued, episodesTotal, message}`; 404 unknown, 400 not
    packageable).
  - `POST /api/items/{id}/takein` — an admin's take-in of a title with the
    library's v2 layout (see [The library](#the-library)), answered
    `{itemId, sent, message}`.

## From a terminal

The service declares what an admin's `zae` can do with it, in a capability
descriptor of version 2 (`internal/capability/catalog.json`), served without
a sign-in at `/.well-known/zaentrum-capability-v2.json`, where portal-api
reads it. The service is `catalog`, its commands run at `/api/manage` with
the admin's sign-in, each one a GraphQL operation or a route of this service:

| Command | Calls |
|---|---|
| `zae catalog titles` | `titles` |
| `zae catalog titles csv` | `GET /api/manage/titles.csv` |
| `zae catalog series` | `titles`, its `view` `SERIES` |
| `zae catalog series csv` | `GET /api/manage/titles.csv`, its `view` `SERIES` |
| `zae catalog missing`, `missing csv` | `episodeGaps`, `GET /api/manage/gaps.csv` |
| `zae catalog episodes <series>` | `episodes`, and `item` for how many there are |
| `zae catalog title <id>`, `person <id>` | `item`, `person` |
| `zae catalog matches <id>` | `matchCandidates` |
| `zae catalog match <id>`, `enrich <id>` | `identify`, `enrichOne` |
| `zae catalog describe <id>` (`--on=false`) | `describeByHand`, with what its plan saw of the match as `seen`; its plan `item` |
| `zae catalog edit <id>`, `unlock <id>` | `updateItem` |
| `zae catalog remove <id>` (`--files`, `--file-wrong`) | `deleteItem`, with the plan's number of episodes as `expectedEpisodes` and what it saw of the match as `seen`; its plan `removalPreview` and `item` |
| `zae catalog track-language <id> <kind> <ordinal> <language>` | `setTrackLanguage` |
| `zae catalog check <id>`, `package <id>` | `validateItem`, `packageItem` |
| `zae catalog reencode <id>` | `reencodeItem`; its plan `item` |
| `zae catalog checks`, `check-match <id>` | `matchChecks`, `item` with its `matchCheck` |
| `zae catalog rules`, `rules check` | `libraryCompliance`, `refreshCompliance` |
| `zae catalog rules csv` | `GET /api/manage/compliance.csv` |
| `zae catalog rework <id>…`, `rework matching` | `queueRework`, `queueReworkMatching` |
| `zae catalog reencode-queue` | `processingOverview`, and `libraryCompliance` for the pace |
| `zae catalog processing`, `failed` | `processingOverview` |
| `zae catalog retry <id> <step>`, `retry all` | `retryStep`, `retryFailed` |
| `zae catalog activity` (`--follow`) | `activity`, `GET /api/manage/stream` |
| `zae catalog settings` | `settings`, by `key` for each of the four keys |
| `zae catalog settings add <key> <value>` | `createSetting` |
| `zae catalog settings set <id> <value>`, `remove <id>` | `updateSetting`, `deleteSetting`; their plan `setting` |
| `zae catalog keys set <key>`, `keys clear <key>` | `setSecretSetting`, `clearSecretSetting`; `keys clear`'s plan `settings` |
| `zae catalog files <id>` | `item`, its `library`, `assets` and `fileTracks` |
| `zae catalog hold <id>`, `unhold <id>` | `holdOriginal`; `unhold`'s plan `item` |
| `zae catalog extras <id>` | `item`, its `extras` |
| `zae catalog extras add <id> <path>` | `addExtra` |
| `zae catalog extras remove <extra>` | `removeExtra`; its plan `extra` |
| `zae catalog extras package <extra>`, `extras package-all <id>` | `packageExtra`, `packageExtras` |
| `zae catalog collections`, `collection <id>` | `collections`, `collection` |
| `zae catalog collections add <name>`, `set <id>`, `remove <id>` | `createCollection`, `updateCollection`, `deleteCollection`; the plan of `set` and `remove` `collection` |
| `zae catalog collections add-titles <id> <title>…`, `remove-title <id> <title>`, `move <id> <title> <position>` | `addToCollection`, `removeFromCollection`, `moveInCollection` |
| `zae catalog collections hand-back <id>` | `releaseCollection`; its plan `collection` |
| `zae catalog libraries`, `folders` | `libraries`, `libraryCount` and `defaultFolder`; `folderChoices` |
| `zae catalog libraries add` | `createLibrary` |
| `zae catalog libraries set <id>`, `remove <id>` | `updateLibrary`, `deleteLibrary`; their plan `library` |
| `zae catalog libraries add-folder <library> …`, `remove-folder <library> <folder>` | `addLibraryFolder`, `removeLibraryFolder`; their plan `library` |
| `zae catalog move <title>… --library <id>` | `moveTitles`; its plan `library`, `titlesFingerprint` and `items` |
| `zae catalog storages`, `storages add <volume>` | `storages`, `addStorage` |
| `zae catalog storages set <name>`, `remove <name>` | `updateStorage`, `removeStorage`; their plan `storage` |
| `zae catalog storages move <id> <storage>` (`--wait`) | `moveTitle`; its plan `movePlan`; `--wait` reads `storageMoves` |
| `zae catalog storages end-move <id>`, `storages moves` | `endMove`, `storageMoves` |
| `zae catalog find <words>` | `items` |
| `zae catalog scan [<library>…]` | `scanLibraries` |
| `zae catalog scans` | `scans` |
| `zae catalog scans files <scan>` | `scanJob`, `scanFiles` |
| `zae catalog scans csv <scan>` | `GET /api/manage/scans/{id}/files.csv` |

`collections set`, `remove` and `hand-back` ask first and send the
`fingerprint` of the collection their plan showed, so one changed since is not
touched (`COLLECTION_CHANGED`; see [Collections](#collections)). The commands
for a collection's pictures come with the choosing of pictures, which is not
built.

`titles` takes `--view movies` or `--view other`, and `titles csv` does too;
`titles`, `series`, `episodes` and `title` say a title's status
([The list of titles](#the-list-of-titles)), and `title` a series' numbers and
an episode's series and the episodes before and after. `series` and `title`
say how many of a series' episodes are missing, `series` and `series csv` take
`--gaps some`, `none` or `unknown` and `--sort gaps`, and `missing` lists every
missing episode, 50 at a time ([Episode lists](#episode-lists)). `episodes` lists a
series' episodes as the query `episodes` answers them, the newest first, 200 at
a time from `--offset`, with how many the series has.

`scan` starts a full scan and asks nothing; a library being scanned answers
with its running scan. `titles`, `series`, `checks`, `collections`, `scans` and `scans files` are
read 50 at a time after a cursor and say how many there are in all, in a line of their own
and not as the page's total: beside one, `zae` v0.6.9 reads no cursor and would
stop after the first page. `ScanJob.took`
(`42 s`, `3 min`) and `ScanFile.file`, the path after its folder for an added
one, are there for these commands, as `zae` works out neither. No command
stops a scan, which no operation does.

`storages move --wait` ends once the title, a series with all its episodes, lies
on the storage, and fails where one stays. It reads one value every 5 seconds,
`StorageMovePage.state`; `StorageMove.waitsFor` (`large: not mounted`) and
`StorageMove.done` (`40 %`) are there for these commands too, and
`StorageMove.file` names the file a title stays for. A move that is tried again
(“another try”) is waited for; one that failed for good (“failed”), or was ended,
or whose title was removed, ends the wait as failed. Of the last two the wait shows
`ended` or `removed` (`StorageMovePage.over`), as there is no move left to list. Its
plan has no line `from` where the titles that would move lie on more than one storage.

`storages set --finished-to <storage>` has the [finished titles](#finished-titles) of a
storage go to another by themselves, `--finished-to stay` ends it. Its plan is
`Storage.passPlan`: how many titles lie there, how much is on record of them, what is free
on the other storage, and whether they fit. `storages` has the columns `to go` and
`not moved`, and `storages moves --state to-go` lists the titles that are still to go.

The commands that change a library or move titles send the `fingerprint` of the
library their plan showed, so a library changed since is not touched
(`LIBRARY_CHANGED`; see [Libraries](#libraries)); `move` sends the
`titlesFingerprint` too, so a title moved since is not touched
(`TITLES_CHANGED`). Where the plan finds no such library or folder, or that the
library can't be deleted so (`Library.deletion`), it says so and `stop` ends
the command; a `zae` that does not know `stop` makes the call, and the service
refuses it. The plans read a fingerprint as `seen`, as `zae … --json` prints
their answer.

A key's value is a secret input: `zae` asks for it, or reads it from a file or
stdin, never from the command line, and no command prints it. `settings remove`
asks by the stored setting's key, and `keys clear` ends where the key is not
set. The settings by name and `settings reset` come with `knownSettings`, which
is not built.

The other commands of a title's pages come with what they call, which is not
built: the `artwork` commands, the `subtitles` commands and `extras sources`; until the
fields are kept by hand one by one, `edit` and `unlock` stay as they are.
`files` prints the states and their lines as the answer says them
(`stateName`, `stateLine`, `ItemLibrary.note`).

`edit` and `match` say `needsOption`: without one `edit` would only lock the
title's fields, and `match` would drop its match and search again, so a `zae`
that knows the word refuses the line before it asks or sends anything.

The words `zae` prints are the descriptor's. A test runs every operation
against the schema as wired, so a change of the schema that a command relies
on fails it.

## Who may do what

The service authenticates bearer tokens of its issuer (and, on an artwork
read, a stream token), then tells three callers apart: an **administrator**,
whose token carries the admin role; the platform's **service account**, a
token issued to one of its clients (`azp`), which the pipeline workers and a
deployment's scan Job mint with client credentials; and an **addon**'s service
account, whose token carries the addon role. Everyone else signed in is a
**viewer**.

| Operation | Who may |
|---|---|
| every GraphQL query and mutation (the catalog with its paths on disk, scan jobs, activity, settings, the deletion log, every change) | admin |
| GraphQL `triggerScan` | admin, service account |
| GraphQL `replaceSource` | admin, service account, an addon `library.replace.clients` names (`deleteOldFile: true` an admin's or such an addon's) |
| GraphQL `takePlace` (where a file goes) | admin, service account, addon |
| `GET /api/manage/stream` (the console's live stream) | admin |
| `GET /api/manage/titles.csv` (and `/titles.csv`) | admin |
| `GET /api/manage/gaps.csv` (and `/gaps.csv`) | admin |
| `GET /.well-known/zaentrum-capability-v2.json` (what the service declares to the CLI) | anyone, without a sign-in |
| `GET /.well-known/zaentrum-facts/<name>.json` (a fact's schema) | anyone, without a sign-in |
| `GET /api/artwork/...`, `/api/manage/artwork/...` (also a person's portrait) | any signed-in caller, or a stream token; a capped viewer, or one limited to some libraries, is answered for a title it may not be served as for a title there is not |
| `GET /api/play/...`, `GET /api/subtitles/...` | any signed-in caller; a capped or limited viewer as for the artwork |
| `GET /api/library/subtitles/languages` (the languages every title is to have a subtitle in) | any signed-in caller |
| `PUT /api/artwork/...`, `/api/analyze/*` (an extra's record and steps too, the workers' rules), segments, chapters, `packaging-complete` (an item's and an extra's), `GET /api/settings` | admin, service account |
| `POST /api/library/migrations/{run}/adopt`, `…/revert` (the library's migration), `POST /api/library/projections`, `POST /api/library/styled` | admin, service account |
| `POST /api/library/reencode`, `GET /api/library/reencode` (the re-encode queue) | admin, service account |
| `POST /api/ingest`, `POST /api/extras` | admin, service account, addon |
| `GET`, `POST /api/library/items/{id}/subtitles`, `DELETE …/subtitles/{subtitleId}` (attached subtitles) | admin, service account, addon; a removal the caller's own attach, an admin any |
| `POST /api/items/{id}/package`, `POST /api/items/{id}/takein` | admin |
| `PUT`, `DELETE /api/segments/items/{id}/byhand/{kind}` (no mark of a kind, and the kind given back to the analyzer) | admin |
| `GET /api/manage/scans/{id}/files.csv` (the files a scan lists) | admin |
| `PUT /api/library/items/{id}/wrong`, `GET /api/library/wrong` (how many people say a title is the wrong one) | chino-api by its signature, no sign-in |

A refused GraphQL field answers with an error whose `extensions.code` is
`FORBIDDEN` and whose message names the role; a refused route answers 403
with `{"error": "..."}`. Introspection and `__typename` answer any signed-in
caller.

A **capped viewer** is one whose access token carries `max_rating`, a whole
number of years (a kid's account), or whose stream token carries the cap
chino-api minted it with. On the artwork, playback and subtitle routes it is
served a title rated at most its cap; one above it, and an unrated one unless
`ratings.unrated_for_capped` says `show`, is answered as a title there is not
(404, or an empty subtitle list), so the answer does not say it exists (see
[Ratings](#ratings)). A claim that is no whole number of years holds its
caller to the strictest cap, 0, and the service says so once in its log. A
token without the claim is not capped.

A person may be **limited to some libraries** (see [Libraries](#libraries)):
their access token carries `libraries`, a list of library ids, or their
stream token the ones chino-api minted it with. The same routes serve them
the titles of these alone and answer every other one as a title there is not;
with a cap too, a title has to be allowed by both. An episode needs its own
library and its series'; an item of no library (an album, a track) is served
to nobody who is limited. An empty list, or a claim that is no list of
library ids, names no library, and the service says the latter once in its
log. A token without the claim is limited to none, and a catalog without
migration 061 serves a limited person nothing. A title moved to another
library is the other's from the next request.

A collection's pictures are given to them only when two or more of its titles
may be served to them (see [Collections](#collections)).

A person's portrait is held to neither, and so may be kept by any cache. The
answers about a title depend on who asks: they carry `Vary: Authorization`,
and a title's artwork may be kept seven days by the caller alone (`private`).

## Limits of a GraphQL request

`/query` (and `/graphql`, and both under `/api/manage`) holds every request to
these limits (`internal/querylimit`). The REST routes have their own.

| Limit | `extensions.limit` | Value | Of the callers' largest |
|---|---|---|---|
| the request's body, variables and all | `request size` | 2 MiB (answered 413) | 10 000 ids, 0.4 MiB |
| the query's bytes | `query length` | 16 KiB | 1 382 |
| fields within fields, fragments spread | `depth` | 20 | 5 |
| fields and spreads, fragments spread | `selections` | 1 000 | 87 |
| pairs of overlapping fields compared | `overlapping fields` | 10 000 | 0 |
| a query's time | `query time` | 5 minutes | 60 s (`zae`'s wait) |

A refused request answers in the GraphQL error form, `extensions.code`
`LIMIT_EXCEEDED`, and none of it is carried out. A mutation has **no** limit of
time: what it does would stop where it is, so it runs as long as its caller
waits. A `GET` with its query in the URL, and a batch, are not taken.

## The key of a call

A command whose declaration says `key` may be called with an
`Idempotency-Key` header (1 to 700 printable ASCII characters), so that a call
made twice acts once (`internal/automation`). The service keeps the key with
the call's first answer for 7 days (`db/migrations/081_command_keys.sql`). A
key is its caller's alone. It is kept for a call that is the command's own
document posted to the GraphQL endpoint by an administrator; every other
request, and every request without the header, is served as before.

| A further call with the key | is answered |
|---|---|
| the same request, its first call answered | the first answer, a refusal as it is; nothing is done |
| the same request, its first call running | 409 `key-running` |
| another request | 409 `key-used` |
| the same request, its first call broke off | 500 `key-broken-off`: what it did is not known |

A call with a key is answered that it failed (`errors`) only where nothing was
done: it was refused before the first write. Every other error, a panic, and an
error after a part was done, such as a series of which one episode could not be
reset, is a call that broke off: it is answered 500 `key-broken-off` at once and
at every repeat of its key, nothing is started again, and what failed is in the
service's log. What was done and committed is answered as done: `hold` and
`unhold` answer from their own write, also where the title's library cannot be
read afterwards.

The key is written down before the call is carried out; where it cannot be,
nothing is done (503 `unavailable`). A call that is carried out runs to its end
whether or not its caller waits, and says every 10 s that it runs. One that
ended without an answer — the service was stopped, or the answer could not be
written down — is taken to have broken off after a minute of silence, and is
never carried out again for its key: it may have done all of its work, a part
or none, which the catalog itself and the service's log say.

## Automations

An automation calls a command that says `automation` in its declaration, and
no other, with a pass of its own (`internal/automation`): a token of type
`automation+jwt`, good for a minute and for one request, signed by portal-api,
whose keys the service reads at `PORTAL_API_URL` (default `http://portal-api`,
`GET /api/portal/pass/keys`). A request that carries one is checked as a pass
and as nothing else:

- the signature (ES256), the type, `aud` `catalog` and the time;
- `request`, the SHA-256 of the method, the path with its query and the body as
  received, a line break between them;
- `command`: it is open to automations, and the body is that command's own
  document, its plan's or what its wait reads, with the values of its inputs and
  nothing more, posted to `/query` or `/api/manage/query`;
- the `Idempotency-Key`, which is the pass's `run/step/call` and which a
  change has to have;
- a pass with `test` changes nothing: what changes is told by the document.

A pass is good if the key it names is in the set portal-api serves at
`PORTAL_API_URL`; its `iss` is not checked. While a key cannot be looked up
anew, a pass that names one the service does not hold is answered 503, not 401.

No route that takes a person's bearer or an addon's pass takes it, and its
holder is no admin: it is answered the fields its command asks for. An error
without a code of its own is answered to it as `failed` and nothing else; its
text is in the service's log, with the run's id. Where the catalog writes who
did something, it writes the automation's name and its run, and beside them
`again` and the newer run that repeats the call. A `queueReworkMatching` of
titles that have changed since its plan is refused, `selection-changed`.

An automation retires by `retire due` alone: `retry` and `retry all` with the
step `retire` refuse it. A hold says who set it
(`db/migrations/082_hold_owners.sql`), and an automation releases only its own:
a title somebody already holds stays theirs. A person who holds a title takes
the hold over, a series' episodes' too, and no automation releases it then. Two
automations cannot both hold one title: the second's `hold` leaves it the
first's.

## Data

The base schema comes with the platform's chart (`files/sql/schema-postgres.sql` and
`schema-extra.sql`, in the ConfigMap `katalog-schema`) and is applied before the service
starts. One `items` table holds every type — `movie`, `series`, `season`, `episode`, and the
scanner's `track` — and `parent_id` links an episode to its season or series. A series'
episodes are those under it and those under its seasons, and one series may have both. Beside it are
`itemexternalids`, `genres` and `itemgenres`, `people` and `itempeople` (a role each),
`itemtags`, `itemartwork` and `itemartworkdata` (the image bytes), `playbackassets` (path,
codec, resolution, bit rate, size, hash, the primary flag), `subtitleassets`,
`mediasegments`, `itemchapters`, `itemprocessingsteps`, `itemdiagnostics`,
`itemtrailerlinks`, `scanjobs`, `enrichmentjobs` and `settings`, each with the
`com_nalet_katalog_` prefix.

The service reuses the existing `katalog` Postgres database **unchanged** — the
lowercase `com_nalet_katalog_*` tables and the computed `katalogservice_*` views.
No migration destroys data: the one that drops anything (035) drops only tables
nothing reads that hold no row. The files in `db/migrations/` apply on top of
the base schema in the order of their numbers, and each is idempotent:

- `028_go_rewrite.sql` creates nothing any more: the two objects it added
  served an integration the core no longer carries (see the file). A catalog
  that applied it keeps them until 035 drops them; nothing reads or writes
  them.
- `029_deleted_items.sql` adds the deletion log, `com_nalet_katalog_deleteditems`:
  every item the catalog deletes, and every person it deletes because no title
  credits them any more (type `person`). A title's credits follow TMDB: read
  from TMDB, they replace the title's credits, and a person left uncredited
  goes. They come in every role TMDB's credits give — its cast as actors, a
  series' creators, and of the crew its directors, writers, producers,
  composers, cinematographers and editors — one credit per person and role.
  A title whose credits change is modified with them (`modifiedat`,
  `modifiedby`), so a record projected from it knows it is stale.
  The service creates the log at startup when it is missing; where its role
  may not create tables, apply the file by hand.
- `030_people.sql` gives a person their TMDB id and details (dates, places,
  biography per language, also-known-as names, locks and field origins), adds
  their images (`com_nalet_katalog_personartwork`) and the cursors of TMDB's
  change lists (`com_nalet_katalog_referencesync`). The service applies it at
  startup when any of it is missing; where its role may not alter the people
  table, apply the file by hand.
- `031_item_locked_fields.sql` gives a title `lockedfields`: with `credits` (or
  `people`) among them, TMDB neither adds nor drops a credit of the title, as
  with `metadatalocked`. Applied at startup like 030.
- `032_credit_details.sql` gives a credit what TMDB says of it besides its
  role: the job (`job`), the character (`charactername`), its place in the
  role (`ordinal`) and a series' episodes (`episodecount`), all unknown for a
  credit older than it. A credit is still the title, the person and the role;
  these change in place. Applied at startup like 030.
- `033_step_retries.sql` gives a processing step what the service keeps to
  retry it: its failures in a row (`failures`), the error of its last failed
  run (`lasterror`), when it is retried by itself (`nextretryat`) and when its
  trigger was last sent again (`dispatchedat`). A step older than it has no
  retry scheduled: the service retries what fails after it, an admin what
  failed before. Applied at startup like 030; without it the pipeline runs
  as before, and nothing retries a step.
- `034_scan_job_runner.sql` gives a scan job the process that runs it
  (`runner`, its host and a tag of the process's start) and its scanner's
  last word (`heartbeatat`), so that a scan the service lost is told from one
  that walks (see [Lost scans](#lost-scans)). A job older than it names no
  runner. Applied at startup like 030; without it a scan a restart cuts short
  says running, as before.
- `035_retired_job_tables.sql` drops what is left of the integration 028
  served: its job table (`com_nalet_katalog_trailerjobs`) and the base
  schema's read model of its job events (`com_nalet_katalog_downloadjobs`,
  with its view `katalogservice_downloadjobs` and the index 028 put on it),
  each only while it holds no row and never with anything else that hangs off
  it. A table that holds rows is kept as it is, and the service says so once
  at startup. Applied at every start: a base schema that creates the read
  model again gets it dropped again.
- `036_item_ratings.sql` gives a title its age rating: the certification TMDB
  gives it (`certification`, "12", "PG-13"), its country
  (`certification_country`, ISO 3166-1 alpha-2), the minimum age it means
  (`min_age`, 0 to 21), an admin's rating that wins over it
  (`min_age_override`) and when TMDB was last read
  (`certification_fetched_at`), and `idx_items_rated_age`, the index of the
  age a title without a parent is held to. An episode carries no
  certification: it is rated as its series. Applied at startup like 030;
  without it no title is rated, and a capped viewer is served nothing.
- `069_original_language.sql` gives a title the language it was made in
  (`originallanguage`, an ISO 639-2 code; `zxx` for a title without dialogue,
  `und` when TMDB names none), as TMDB's `original_language` says. Enriching
  a movie or a series writes it, unless the title is locked; an episode has
  its series'. Titles matched before it are read for it once, in the
  background, a minute after startup (hourly again while there is no TMDB key
  or a title could not be read). katalog-api serves it, and chino-stream
  marks a title's audio tracks in it. Applied at startup like 030.
- `037_track_languages.sql` keeps a title's source tracks as the packager
  read them (`com_nalet_katalog_itemtracks`: each audio and subtitle track's
  language tag, title tag, a subtitle's format and whether it is forced) and
  an admin's language of a track (`com_nalet_katalog_itemtracklanguages`, an
  ISO 639-2 code), both keyed by the item, the kind and the ordinal (see
  [Track languages](#track-languages)). Applied at startup like 030; without
  it no track's language can be set, and the packager labels every track as
  its source tags it.
- `038_subtitle_forced.sql` gives a subtitle `isforced`: whether it is
  forced, as its package says; false for a subtitle file beside a source,
  and for a subtitle older than it until its title is packaged again.
  Applied at startup like 030; without it no subtitle is kept as forced.
- `039_item_extras.sql` keeps a title's extras
  (`com_nalet_katalog_itemextras`, one row per extra keyed by its extraId):
  its kind, title, language and season, its file with its size and quick
  hash, how it was taken in, what a viewer is shown (order, hidden, label),
  where its packaging stands, its package and its removal, with the indexes
  of an item's extras, of a live extra's file (one extra per file) and of
  the extras the sweep sends and heals (see [Extras](#extras)). An item's
  rows go with it. Applied at startup when its table or an index of it is
  missing; without it no extra is taken in, and katalog-api lists none. A
  read-only role (katalog-api's) needs a grant on the new table.
- `040_library_v2.sql` keeps the library record's paths (see
  [The library](#the-library)): a title's originals
  (`com_nalet_katalog_itemsources`: where each arrived, its size and quick
  hash, whether it is present, being retired, deleted after packaging or
  removed, its record and its deletion's event) and its package runs
  (`com_nalet_katalog_itemversions`: building, complete, superseded or
  removed, one complete one at most, where each is and how far it was
  verified); when a title's `item.json` was written (`recordedat`), the
  `modifiedat` its projection reflects (`libraryprojectedat`, a person's
  too) and whether its originals are held (`retirehold`); the source and
  the version a playback row is of; an extra's package, record and the
  deletion of its original. Nothing reads them while `library.layout` is
  `legacy`. Applied at startup when any of it is missing; katalog-api's
  read-only role is granted the new tables.
- `041_library_projection.sql` marks a title changed (`modifiedat`) when
  anything its projection holds changes: its genres, tags, credits,
  reference ids, artwork and trailer links, a recorded extra's order,
  visibility, label or removal, an episode added, moved or deleted (its
  series), a credited person renamed, a person's portraits (the person).
  Its triggers are statement-level, so a statement marks a title once.
  Applied at startup after 040.
- `042_playback_item_index.sql` indexes a title's playback rows
  (`idx_playbackassets_item`), which katalog-api reads by title.
- `043_reencode_queue.sql` adds the re-encode queue
  (`com_nalet_katalog_reencodequeue`): a title a row, its state (`queued`,
  `sent`, `done`, `failed`), what queued it (`items`, `held`, `all`), when
  and by whom, when it was sent and ended, and why it waits or failed; one
  row a title while it waits or is sent. A deleted item's rows go with it.
  Applied at startup when missing; katalog-api's read-only role may read it.
- `044_library_takein.sql` lets a version be `taken`: its folder holds its
  original and no package (see [The library](#the-library)). Applied at
  startup when missing.
- `045_multi_episode_files.sql` gives an episode that another episode's file
  covers `coveredby`, the id of that episode, its holder (see
  [One file, several episodes](#one-file-several-episodes)), null on every
  other item, and `idx_items_coveredby`, the index of a holder's covered
  episodes; and a scan job its `report`, what its scan passed over and left
  alone (see [Disc images](#disc-images)). Applied at startup when any of it
  is missing; without it a file covers the episode its name numbers first
  and no other, as before, and a scan says what it passed over in the log
  alone.
- `046_series_scan_title.sql` gives a series `scantitle`, the name the
  scanner made it under, in lower case, and `idx_items_series_scantitle`, the
  index of it: the scanner finds a series by it before its sort title, so a
  show enrichment renamed stays one series. Applied at startup when any of
  it is missing; without it the scanner finds a series by its sort title
  alone, as before.
- `047_identity_indexes.sql` indexes what a title is found by its identity
  by (`idx_itemexternalids_identity`, a source and its id), an item's ids
  (`idx_itemexternalids_item`) and an item's children (`idx_items_parent`),
  which [ingest by identity](#by-identity) and katalog-api's holdings read.
  Applied at startup when any of them is missing.
- `048_attached_subtitles.sql` gives a subtitle what the catalog keeps of
  one [attached to a title](#attached-subtitles) once its version is in the
  library: `origin` (how it was made; null for the title's own), `issdh`,
  `versionid` (the version it follows), `sha256` (its file's hash, which
  names the file), `attachedby` and `attachedat`. Applied at startup when
  any of them is missing; without it no subtitle can be attached, and a
  package is taken in as before.
- `049_catalog_search.sql` is what katalog-api's ranked search finds titles
  and people by. Four functions normalize a title, a name or a plot as a
  search reads it: lower case, accents off (unaccent's rules), apostrophes
  dropped ("Widow's" is "widows"), every other mark a space
  (`com_nalet_katalog_search_text`); the same with the marks inside a word
  dropped too, so "Spider-Man" is also "spiderman" and "S.W.A.T." "swat"
  (`com_nalet_katalog_search_joined`); the words of both
  (`com_nalet_katalog_search_words`) and the words of a plot
  (`com_nalet_katalog_search_plot`). They are immutable, and a change of
  what one returns makes new functions and new indexes, never an edit of
  these. Ten indexes hold them: a title's words, its text by type (for "the
  title is the query" and "begins with it"), its trigrams (a title close to
  the query), a series' `scantitle` (046), a plot's words, a person's name
  the same three ways and their other names (030), and a person's credits
  (`idx_itempeople_person`). It needs the `unaccent` and `pg_trgm`
  extensions, which it creates when they are missing and the role may.
  Applied in the background after startup, each index on its own and
  CONCURRENTLY: a build blocks neither the catalog's reads nor its writes and
  rewrites nothing, but waits for the transactions that began before it. A
  build that was cut short (a restart in the middle) leaves an invalid index,
  which the next start drops and builds again; one instance builds at a time
  (an advisory lock); a build that failed is tried again every ten minutes.
  A catalog of 78,000 items and 16,000 people builds them in seconds.
  katalog-api searches as before until all of them are valid. Where the role
  may not create them, run the file by hand with psql, each statement after
  a `--@index` line on its own, outside a transaction.
- `050_library_write_through.sql` marks a title changed when its marks
  change, its chapters (`com_nalet_katalog_itemchapters`) or its intro,
  recap and credits ranges (`com_nalet_katalog_mediasegments`), which its
  projection shows (`metadata.json` `marks`), whoever writes them: the
  analyzer's `PUT` and `DELETE` of them, a series' reset, the chapter
  database's; as 041 does, a statement marks a title once. It also marks a
  title when one of its extras is inserted or deleted recorded and not
  removed, the items of a genre renamed, and a person whose projected
  columns change unless the statement sets `modifiedat` itself (when the
  catalog last asked TMDB about them moves nothing). The version that plays
  and the file that covers an episode are marked by their writers
  (packaging-complete, the links of covered episodes), not by a trigger: an
  adopt writes the versions and links its staged projections show already.
  Applied at startup after 041 when any of it is missing.
- `051_library_compliance.sql` keeps the rules the transcoder and the
  packager report they run with (`com_nalet_katalog_workerrules`: a worker
  a row, its version, its rules as it reported them, the hash of what the
  check reads of them, when it reported and when they last changed) and
  what the library's compliance check found of each movie and episode
  (`com_nalet_katalog_compliance`: the rules it breaks and the findings,
  the sizes of its original and its package and the estimate once it is
  processed again, why a rule was not checked of it, the rules it couldn't
  hold it against (`uncheckedrules`, which a later build of 051 adds to a
  table without it), why processing it
  again can't help as its original's record or its failed step tells, the
  facts the check read of its records and of which records, so that it
  reads them again only once they change, the hash of the rules it was
  checked against, when it was marked to be checked again and when it was
  checked; see [Library compliance](#library-compliance)). A deleted item's
  row goes with it. Applied at startup when any of it is missing; without it
  no rules are kept and nothing is checked.
- `052_retire_runs.sql` keeps an admin's lists of titles whose originals
  are retired (`com_nalet_katalog_retireruns`: a run a row, its state, a dry
  run or not, the dry run whose titles it retires, who asked, when it began
  and ended, why a stopped or failed one ended)
  and how each title of a list fared (`com_nalet_katalog_retirerunitems`, in
  the list's order: its name when the run began, the original the run
  retires of it and the version it checked it against, its result and why,
  its original's size, of a title a dry run would retire the digest of what
  retiring it gives up, of a run's title what its dry run found of it and
  when, and that the run began to retire it, which a run that resumes goes
  on from); one run runs
  at a time (`idx_retireruns_running`). A run and its titles are kept once
  it is done, a deleted title's row too: the record of what was retired, on
  whose word. Applied at startup when any of it is missing; without it no
  list is run (see
  [Retiring the originals of a list](#retiring-the-originals-of-a-list)).
  051 and 052 are applied under an advisory lock of the catalog's, each
  asked for again once it is held: of instances that start at once, one
  applies them and the others find them in place.
- `053_styled_subtitles.sql` keeps what a styled subtitle's package keeps
  beside it: the script (ASS/SSA) the packager keeps as it is beside the
  subtitle's WebVTT file (`com_nalet_katalog_subtitleassets.styledpath` and
  `styledformat`, `ass`; null of a subtitle without one), and the fonts the
  original carried, which the package carries for a player that draws
  styles (`com_nalet_katalog_fontassets`, a font file of the package a title
  plays a row: its path, its format — `ttf`, `otf`, `ttc`, `woff`, `woff2` or
  null — the names a style or an override tag asks for it by, its place among
  the package's fonts, the original's attachment it was taken from, and the
  version whose package holds it, null for the package store's; its id is
  name-based, so the same font of the same package keeps its id and its
  URL). `packaging-complete` writes them with the package's other rows, as
  `package.json` (or the package store's `manifest.json`) names them —
  `subtitles[].styled`, `fonts[]` — a subtitle row by the file it names, and
  takes away what a new package keeps no more; an adoption registers those of
  the package each title plays, and its revert takes them back. A font goes
  with its title (a foreign key, `ON DELETE CASCADE`), however the title is
  deleted. Every client reads the WebVTT file as before. Applied at startup
  under the same lock when any of it is missing, waiting for each lock 3
  seconds at a time and giving way 2 seconds between, 6 times in all — every
  read of the subtitles' table queues behind its `ALTER` while it waits —
  then left for the next start; without it no styled original or font is
  kept. See [Styled subtitles and their fonts](#styled-subtitles-and-their-fonts).
- `054_picture_areas.sql` keeps each title's picture area, the part of its
  frame its picture fills (`com_nalet_katalog_pictureareas`: a movie, an
  episode or an extra a row, its state, the frame and the area in pixels,
  the file measured and what it is, the measurement's version, its frames,
  its cost and why it is unknown or failed, and the backfill's claim of it,
  its runs and failures), and the view of the rows of what each title plays
  now (`com_nalet_katalog_currentpictureareas`, which katalog-api reads),
  with SELECT on both for the read-only role; see
  [Picture areas](#picture-areas). A deleted item's rows go with it, its
  extras' too. Applied at startup under the same lock when any of it is
  missing; without it no area is kept, and the players fit the frame.
- `055_chapter_reads.sql` keeps the last read of each title's chapters
  (`com_nalet_katalog_chapterreads`: a movie or an episode a row, its
  state, its reader, whether a none is confirmed, the original read, the
  original the chapters in the catalog were read of, the chapters a read
  replaced (to undo), the marks found and the chapters written, what read
  it, why it failed, the catalog's last read of its source record, the
  backfill's claim of it, its runs, its failures and its storage's, and an
  admin's decision),
  the backfill's claims (`com_nalet_katalog_chapterclaims`), and the view
  of the titles whose original is still needed for their chapters
  (`com_nalet_katalog_chaptersmissing`), with SELECT on all three for the
  read-only role; see [Chapters](#chapters). The view reads 040's
  originals and 051's records, so it is applied after them, at startup
  under the same lock when any of it is missing; without it a read writes
  the chapters it found and keeps nothing else, and no backfill reads them
  again. A deleted item's rows go with it.
- `056_superseded_sources.sql` lets an original another file took the place
  of be `superseded` (`com_nalet_katalog_itemsources.state`), with the source
  that took its place (`supersededby`, kept while it is retired and after,
  which tells its retirement from another's) and since when
  (`supersededat`), and keeps the key a replace was asked with
  (`replacekey`, one key one source of a title); see
  [Replacing a title's file](#replacing-a-titles-file). Applied at startup
  under the same lock when any of it is missing; without it a replace that
  deletes the old file, or is asked with a key, is refused (`SOURCE_BUSY`).
- `057_superseded_decisions.sql` keeps what holds a superseded original for
  an admin and what an admin decided of it (`com_nalet_katalog_itemsources`):
  why it waits (`supersededhold`: what deleting it gives up against its
  title's master, and what of that `library.superseded.accept` does not
  name), the master it waits against (`supersededholdfor`), what it gives up
  (`supersededlosses`, the deletion gate; none when no record tells), the
  decision (`supersededdecision`, `accept` or `keep`), what an accept gave up
  (`supersededaccepted`), by whom and when (`supersededdecidedby`,
  `supersededdecidedat`); see [The library](#the-library). Applied at startup
  under the same lock when any of it is missing; without it the retire job
  retires no superseded original, and `supersededOriginals` lists none.
- `058_source_captions.sql` keeps what the analyzer's reads found of the
  closed captions of each original (`com_nalet_katalog_sourcecaptions`: read
  or failed, its windows, whether one shows captions, the ffprobe that read
  it, the frames it decoded and the length it placed them by, the streams of
  captions of their own it found and what of the file is off the closing
  rule's lists; the size and quick hash of the file the read is of and of
  the one the claim handed out, the length and the time of the record the
  claim handed out, and a finding of that file and record, `lengthMismatch`;
  the claim, the failures in a row and when it is handed out again); see [Closed
  captions](#closed-captions). Applied at startup under the same lock when
  any column of it is missing or one of an earlier shape is there (a
  catalog that applied one before a release has its reads read again);
  without it the captions backfill hands out nothing, and no original whose
  captions are not read is retired.
- `059_captions_retire_waiting.sql` adds to it which originals a retirement
  waits on for their captions alone (`retirewaitingsince`: since when the
  retire job found nothing else keeps them), which the captions backfill
  hands out first. Applied at startup after 058 under the same lock when it
  is missing; without it the captions backfill hands out nothing.
- `060_captions_read_span.sql` adds to it the frame step a claim notes of
  the picture (`claimspanstep`), the span a read kept says it read
  (`readspan`), which the gate holds it to again, and the finding
  `unscanned`. Applied at startup after 058 under the same lock when it is
  missing; without it the captions backfill hands out nothing, and the gate
  takes no read.
- `061_libraries.sql` adds the catalog's libraries
  (`com_nalet_katalog_libraries`: an id a token can name, never changed and
  never given again, a name, a kind, `movies` or `shows`, and when it is
  scanned), their folders (`com_nalet_katalog_libraryfolders`; the default
  folder, `isdefault`, is the scan root and holds no path) and each title's
  library, `library_id` of a movie, a series, a season and an episode; see
  [Libraries](#libraries). A role gets the rights on the two tables that it
  has on the items, so a read-only role reads them. Applied at startup under
  the same lock when any of it is missing; without it no title has a library.
- `062_first_libraries.sql` makes the first libraries of a catalog that holds
  titles without one, and puts every title into the one of its kind, in one
  transaction. Nothing else of a title changes. The catalog is read
  meanwhile; what writes a title waits. Applied at startup after 061 under
  the same lock when a title has no library.
- `063_library_moves.sql` holds the rules of a title moved between libraries,
  for every writer: a library there is not is refused, and so is a move into
  one of the other kind; a series or a season that changes its library takes
  its seasons and episodes with it, and none of them leaves it alone; two
  libraries of one kind never both have the default folder. It writes nothing
  of a title. Applied at startup after 062 under the same lock when any of it
  is missing; without it no operation changes a library.
- `065_source_folders.sql` adds to an original the library folder it was taken
  in from (`folder_id`): `default`, an added folder's id, which stays when the
  folder is taken out of its library, or null, not known, which is not the
  default folder. It adds a column that may be null and has no default, so it
  writes no row and holds its lock for an instant, whatever the catalog holds.
  Applied at startup under the same lock when it is missing, waiting for the
  table 3 seconds at a time, six times at most, so that no reader waits longer
  behind it; still in use then, the next start tries. The originals from before
  it get their folder from the service, in the background after each
  start, 1000 at a time, where their row still says for certain where they lay;
  one whose record took its place from the row stays not known. Without it an
  episode whose original is in the library is told by its library alone.
- `066_library_scans.sql` gives a scan job its library, what started it and how
  many files it added, found changed, found gone and passed over; lists those
  files (`com_nalet_katalog_scanfiles`); lets one scan of a library run at a time
  (`idx_scanjobs_running`); and gives a title's file, in its asset, when it was
  last modified (`filemodifiedat`) and since when it is gone (`missingsince`),
  which triggers take away when the asset is given a file; see
  [Scanning](#scanning). The roles that may read the titles may read the scans'
  files. It writes no row. Building the index of the assets'
  paths reads the assets once, their readers and writers waiting meanwhile:
  0.2 seconds for 100,000 titles where it was measured, longer on a slow disk.
  Applied at startup after 061 like 065, with the same waits; without it one
  scan walks every folder and lists nothing, and no title is marked.
- `068_library_watches.sql` makes one empty table, `com_nalet_katalog_librarywatches`:
  whether the folders of a library are watched, since when, and why not; see
  [As files arrive](#as-files-arrive). It touches no other table. A first library that is made
  once every library was deleted has the mode `manual` when each of those had it
  (`com_nalet_katalog_first_library`, 061). Applied at startup after 066 when any of it is missing;
  without it no folder is watched, and a library with the scan mode `watch` is scanned every
  night alone.
- `070_collections.sql` adds the [collections](#collections):
  `com_nalet_katalog_collections`, their titles in order
  (`com_nalet_katalog_collectionitems`), their pictures
  (`com_nalet_katalog_collectionartwork`) and the series of films whose
  collection an admin deleted (`com_nalet_katalog_collectionsdeleted`), and a
  trigger that takes a title given another type than `movie` or `series` out of
  its collections; a title that is deleted leaves them by the foreign key, so an
  instance that knows of none keeps them right too. The roles that may read the
  titles may read the four tables. It writes no row and rewrites no table. Its
  foreign key and its trigger lock the titles for their writers, not their
  readers, until it is committed, a few milliseconds for 100,000 titles where it
  was measured: applied at startup after 068 when any of its tables, their
  columns, its indexes or its trigger is missing, waiting a few seconds at a
  time, and without it the catalog keeps no collection. A table that is there
  without one of its columns is not made a second time, and the start says so.
- `071_sidecar_files.sql` makes four empty tables, `com_nalet_katalog_sidecarfiles` (the files
  read beside a title and what each gave), `com_nalet_katalog_handfields` (the genres and texts
  an admin set), `com_nalet_katalog_beforefiles` (what a title is called apart from its files)
  and `com_nalet_katalog_genresgone` (titles whose genres were a file's that gives them no
  more); see [Details beside the files](#details-beside-the-files). It gives the roles that may
  read and write the titles the same on them, and makes an index on
  `com_nalet_katalog_itemgenres (item_id)`. **Where the catalog holds titles already it also
  writes `scan.sidecars` = `off`** (unless the setting has a value), so that an update changes
  nobody's titles; a new installation has no value and reads the files. Applied at startup: the
  index waits for the writes on its table a few seconds at a time, so that later writes are not
  held up, and a table written throughout leaves the migration to the next start. Without it no
  file beside a title is read.
- `072_film_series.sql` makes two empty tables for the
  [collections of series of films](#collections-of-series-of-films):
  `com_nalet_katalog_filmseriesreads` (the films TMDB was asked for their series, by which id and
  when, and those matched to another film while it did not answer) and
  `com_nalet_katalog_filmseries` (the series whose name, text and pictures were asked for, and
  when). They hold nothing a person set and are filled again by asking. The roles that may read
  and write the titles may do the same to them. Applied at startup after 070, waiting for
  the titles a few seconds at a time; without it, or without 070, a film's series is kept with its
  ids and the catalog makes no collection.
- `073_handed_over_identity.sql` keeps where a title's identity comes from, so
  that a file a scan took first gets the identity it is
  [handed over](#a-file-a-scan-took-first) with: of each reference id
  (`setby`: `file`, matched by the file's name; `handover`; `person`; none of a
  row from before), and of each title what its name, series and numbers come
  from (`namedby`, the same), whether it was handed over (`handedover`), and
  whether enrichment replaces what an old match left of it (`rematch`). Applied
  at startup after 072; it rewrites no table. It locks the titles and then
  their ids for an instant, waiting for each a few seconds at a time, so that
  whoever reads or writes them is not held up; where they are in use throughout
  it is left to the next start. Without it an identity handed over second is
  dropped, as before.
- `074_superseded_hold_check.sql` keeps, of a superseded original the retire job holds, the number
  of the deletion check that held it (`supersededholdcheck`, null of a hold from before it): held
  by another one, it is looked at again. It adds a column that may be null and has no default, so
  it writes no row. Applied at startup after 057 under the same lock when it is missing; without
  it the retire job retires no superseded original.
- `078_held_packages.sql` keeps, of a held original, which packages of its title it was held
  against (`holdpackages`, the hash of their `.complete` files), where it is held for numbers they
  don't say: once one changes, the retire job asks it again. A hold for anything else is noted `-`
  and not asked again for it; one from before the column is noted once by what the deletion check
  says of it then, without asking it again. It adds a column that may be null and has no default. Applied at startup
  under the same lock when it is missing; without it a hold is asked again for another version or
  check alone.
- `075_caption_scans.sql` adds to the closed captions' reads (058) how the scan of every packet of
  each original stands: whether its claim asks for one, what the last one came to and why, its
  failures and when it is asked for again, and the file and the record it is of; to the hand-outs
  which were for a scan; and the table `com_nalet_katalog_captionscanners`, when an analyzer that
  can make a scan last asked for work. See [Closed captions](#closed-captions). It changes no read.
  Applied at startup after 060 under the same lock when any of it is missing; without it the
  captions backfill hands out nothing.
- `076_title_fields.sql` keeps where the value of each of a
  [title's fields](#a-titles-fields) comes from (`fieldsources`) and its original title
  (`originaltitle`), two columns of the titles that may be null. Two triggers write a locked
  title's title, sort title, year, tagline and description to `com_nalet_katalog_handfields`
  whenever a title is locked, whoever locks it, also a service from before the migration; the
  titles locked already get those rows once. A title that is not locked gets the original title
  its details file gave when it was read. No other value of a title changes. Applied at startup
  after 071; it locks the titles until it is committed, waiting for them a few seconds at a
  time. Without it no field says its source and no original title is kept.
- `080_storages.sql` adds the [storages](#storages) titles are kept on: the table
  `com_nalet_katalog_storages`, the column `storage_id` of the titles (null for the first storage),
  and `com_nalet_katalog_storageplaces`, the room promised on them. It writes no row and no path: a
  catalog with one storage has none in either table. Applied at startup, waiting for the titles a
  few seconds at a time; without it the catalog has one storage and no second can be made.
- `081_command_keys.sql` adds the [keys of calls](#the-key-of-a-call): the table
  `com_nalet_katalog_commandkeys`. Applied at startup; without it no call with a key is carried out.
- `082_hold_owners.sql` keeps [who set a hold](#automations) on a title's originals, and clears
  the name when a hold is released. Applied at startup after 040, waiting for the titles a few
  seconds at a time; without it no automation holds or releases a title.
- `083_volumes.sql` adds `com_nalet_katalog_volumes`, where each volume is mounted here (`name`,
  `place`, `since`), for the services that mount nothing and read the records' full paths
  ([Files by name](#files-by-name)). No path of any other table changes. Applied at startup before
  anything reads a path; whoever may read the titles may read it. Without it katalog-api names
  files by full paths.
- `084_episode_lists.sql` makes two empty tables for the [episode lists](#episode-lists):
  `com_nalet_katalog_episodelists`, a series' list with the match it was read of, when, and
  whether the series has ended, and `com_nalet_katalog_listedepisodes`, its episodes. A series
  removed takes its list with it. Applied at startup, waiting for the titles a few seconds at a
  time; without it no series' episode list is kept.
- `085_storage_moves.sql` makes the empty table `com_nalet_katalog_storagemoves`, the [titles that
  move](#moving-a-title) to another storage: a row a move, from its order until the title's old
  folder is gone. Applied at startup; without it no title moves.
- `086_removed_marks.sql` makes the empty table `com_nalet_katalog_removedmarks`, the kinds of
  marks an admin said a title has none of, a row a title and kind. Applied at startup; without it
  none is recorded (`PUT` and `DELETE …/byhand/{kind}` answer 503).
- `087_finished_to.sql` adds `finishedto` to `com_nalet_katalog_storages`, where a storage's
  [finished titles](#finished-titles) go, `stay` for each there is, and `orderedby` to
  `com_nalet_katalog_storagemoves`, whose order a move is, `admin` for each there is. Applied
  at startup; without it no title moves. A catalog from before it knows neither column: it
  carries out the few moves that wait as if an admin had ordered them, and orders none by
  itself.

## Track languages

A source's audio and subtitle streams are tagged with a language or not, and
not always rightly: a film without dialogue tagged `und`, English tagged
`und`. An admin sets the language a track plays as.

- **Codes.** A language is an ISO 639-2 code, three lowercase letters, in the
  B (`ger`) or the T form (`deu`). `zxx` is no linguistic content, a film
  without dialogue, shown as "No dialogue"; `und` is undetermined, shown as
  "Unknown".
- **A track** is its kind, `audio` or `subtitle`, and its ordinal: its place
  among the original source's streams of that kind in ffprobe's order, 0
  first (audio 0 is the first audio stream), counting a stream the
  transcoder leaves out too (a `mov_text` subtitle). It plays as the
  language an admin set, else the one its source tags it with, else `und`.
- **Setting one.** `setTrackLanguage(itemId, kind, ordinal, language)` sets
  it; `language: null` clears it. An item without a source file has no
  tracks. Once a package has reported the source's audio tracks an audio
  ordinal it did not report is refused, as a package carries every audio
  stream of its source; a subtitle's ordinal is not checked. The packager
  labels the track with it, found by its ordinal in the source, when it
  next packages the title: `reencodeItem` packages a packaged title again,
  and the packager reads the record then.
- **The source's tracks** are what the packager's manifest lists:
  `renditions.audio`, one entry per audio stream at its `idx`, and the
  `subtitles` with an id `sub<N>`, the subtitle at N among those of the file
  it packaged, except one marked `external` (the packager's rendition of a
  subtitle file). An entry that names its `ordinal` among the source's
  streams is at that ordinal. An encode leaves out the subtitle streams
  Matroska cannot copy, and the subtitles after one count lower in its
  package than in the source: for such a title the ordinals of the
  subtitles listed are the package's. packaging-complete records them;
  `backfillSourceTracks` reads them from the manifests of the packages on
  disk, for those packaged before. An item's `tracks` lists each with its
  `sourceLanguage`, `languageOverride` and `effectiveLanguage`; a language a
  package reports that equals an admin's says nothing of the source's tag,
  which the track keeps. The manifest's languages are the ones the tracks
  play as, as the packager labels them, and so are the subtitles and the
  packaged asset's audio language packaging-complete writes.
- **The worker record** (`GET /api/analyze/items/{id}`) names the languages
  set and the subtitle files the scanner found beside the source
  (`<video>.<lang>.srt|vtt|ass|ssa`), each key left out when there is none,
  so an older packager reads it as before. A file is named as the packager
  takes it: at its absolute path on the library storage, in the source's
  folder or below it, a `.srt`, `.vtt`, `.ass` or `.ssa` file of at most
  50 MB, by path. One that is not there, or that cannot be looked at, is named
  all the same: the packager asks for it again, waits for it, or says in its
  step that it is missing. Any other the title has a row for (no regular file, a
  larger one, one that lies elsewhere) is left out, and the details of the
  `package` or `takein` step that ends without it name it:
  `subs_left_out=<name>,<name>`, before the packager's own `subs_missing=`.
  Where the original lies in its version's folder, its subtitle files are told
  by the copies its source's record keeps of them, and a file has to be read
  to find its copy. One that is not there is then not told, and named in the
  step like any other left out, as is one without a copy. While its disk may be
  away, and while it or the record cannot be read, the packager is answered
  503, so that its run waits (500 where this service may not read it), with the
  file's name. The `package` or `takein` step it waits in says
  `waits_for=storage subtitle_file=<name>` (`waits_for=permission` for the 500,
  `record=<name>` where it is the source's record that cannot be read) until the
  record is handed out with the file, or the step fails for its worker's
  silence. A `package` step made only to say so goes with that record, and a
  change of the library's layout does not wait for it.

  A disk may be away when a library's volume is not mounted, when a configured
  folder (the media root, the arrivals, the record's folders, a library's) is
  missing or is itself empty, or when a link in the way leads nowhere. A folder
  below a configured folder that is empty was emptied by whoever removed the
  last file in it: **a disk mounted below a configured folder has to be a
  library folder of its own**, or its empty mount point counts as emptied and
  the files on it are left out. Nor is a disk told to be away once something was
  written into the folder it is mounted on.

  The packager is the worker asking as far as the item's steps tell: while a
  take-in is open, or while the package is not done and no transcode step is
  unfinished. That is so once the transcode has ended, and also without a
  transcode step: a title that has only a `scan` and a `chapter` step is
  answered 503 too. It is not so for a title with no step, nor for one taken
  in after its package failed until the package is enqueued again; for those
  two a file the service may not read is still answered 500. A package step
  that failed keeps what it says and names no file. Every other worker reads no
  subtitle file and gets the record without `subtitleFiles`, with
  `"subtitleFilesWithheld": true`. A packager that reads that (its step changed
  between its two readings) has to wait and read the record again. A step that
  ends while the names cannot be told says `subs_left_out=unknown`:

  ```json
  {"id": "…", "type": "movie", "title": "Sintel", "path": "/var/lib/katalog/media/Sintel/Sintel.mkv", "…": "…",
   "hasOwnPoster": true, "hasOwnBackdrop": true,
   "trackLanguages": [{"kind": "audio", "ordinal": 0, "language": "eng"},
                      {"kind": "subtitle", "ordinal": 0, "language": "ger"}],
   "subtitleFiles": [{"path": "/var/lib/katalog/media/Sintel/Sintel.en.srt", "language": "eng",
                      "label": "English", "forced": false}]}
  ```

  A subtitle file's language is the code its name gives as an ISO 639-2 code
  (`de` as `deu`), `und` when it gives none; `forced` is a JSON boolean,
  false for every file the scanner records. The packager converts each file
  to WebVTT and packages it after the source's own subtitles, marked
  `external`, never the default unless forced; the scanner marks no subtitle
  file the default.

## Identify

`identify(id, title, tmdbId)` matches a title by hand: a TMDB id pinned, or a
search with a corrected title. A title sent as a details file gave it is not
searched for ([details beside the files](#details-beside-the-files)).

A movie or a series matched to another one is wholly the one or wholly the
other, whoever reads it and whenever the service stops:

- **Asked first.** TMDB is asked for the match's details and its age rating
  before anything is written, and while it is asked no title is held. Without
  a key, or an answer to one of the two, nothing changes and `identify` is
  refused with `ENRICHMENT_UNAVAILABLE`; a match that is not found changes
  nothing either (`not_found`). That TMDB has no rating for it is an answer.
- **Written at once**, in one transaction that begins with the age rating: the
  ids, the title, year, texts, genres, rating, length and original language,
  the series of films, and who made the match. What the new match has none of
  is empty. In it goes what the old match brought: its cast, its trailers,
  those with a local copy too (the copy's file is not touched), its poster,
  backdrop and logo, for which the frame the analyzer took of the title's own
  file stands in, and the chapters and marks looked up by it. `identify`
  answers then.
- **Fetched after**: the poster and backdrop, the cast, the trailers, and the
  chapters where the catalog looks them up. Each is written only while the
  title still has that match. What does not come is due, and is tried again
  after a minute, then twice as long each time, once an hour after the tenth;
  it is never given up, no restart loses it, and the title's `tmdb` step says
  what is due and how often it was tried. The marks are the analyzer's to look
  up: the next sweep of the retries sends the title's `tidb` step. It sends none
  of a title without its original, of a disc image, or without a file: there the
  step ends `skipped`, and says why, and the title is as finished as before.
- **A series' seasons and episodes** lose in the same transaction what the old
  match gave them: texts, ids, pictures, credits, and the marks looked up by
  it, and the list of its episodes goes too. An episode is called what its
  file's name says of it until the new match's name is there, one whose file is
  another episode's what that file's name says, or by its numbers (`S01E04`)
  where the file's name says nothing. The episodes are asked for after the
  series, one by one, are due with it until all are there, each with its still,
  and are read on where a stop broke them off; the list is read after them. An
  episode looked up by itself that gets no answer fails and is retried, every
  hour once its runs are used up; that TMDB does not know it counts only for the
  match the series has. The transaction holds the series and then its seasons
  and episodes, by their ids, as a removal does; whoever writes one of them
  waits for it.
- **What stays**, whatever the match: what an admin set (fields, an age, marks,
  trailers, tags, a collection), what a file beside the title gives, the
  title's own file with its tracks, packages, subtitles, frames, and the
  chapters and marks read from it, and an addon's extras. A chapter from before
  the catalog noted where chapters come from (migration 092) stays too: nobody
  can tell. People stay in the catalog when their last title loses them, until
  a refresh finds nobody credits them. Of a locked title only what a match
  alone gives changes, whoever makes the match: its cast is the new match's, and
  its fields stay, its credits too where they are locked by themselves.
- **The same match again** by an admin reads all of it anew: what it has none
  of is emptied, its pictures, cast and trailers are replaced once the new
  ones are there, and the chapters and marks looked up stay. So it mends a
  title an older release left as a mix of two.
- **Two at once**: the last to be written is the title's, wholly. A look-up, a
  refresh, a change list or a backfill that asked for the old match writes
  nothing of it: each compares the match, its revision and its id, in the
  transaction that writes. A title without a match counts as revision 0 without
  an id, so of two look-ups of a new title the second finds the first one's.

A match enrichment makes in place of another, by the ids of a details file or
of a file handed over, is put in place the same way. A first match also waits
for its age rating: without an answer the step fails and is retried, and once
its runs are used up it is taken up again every hour. A film TMDB does not know
and OMDb does is matched by its IMDb id alone: it has no `revision` and no fact
tells of it.

A refresh (enrichment, the sweep, the change lists) of the match a title has
adds genres, keeps the rating, the cast and the trailers when TMDB cannot be
asked, and replaces TMDB's trailers with the list TMDB answers, an empty one
too.

Without migration 092 (`db/migrations/092_match_whole.sql`, applied at startup
after 090 as soon as it gets its locks) a title is matched part by part: its
genres, trailers and artwork are replaced one after the other, those of the
episodes the new match knows alike; TMDB's trailers with a local copy stay; and
an identify that finds no match changes none of them.

### The titles to choose among

`matchCandidates(id, title, year)` answers at most ten titles a movie or a
series may be matched to, movies for a movie and series for a series, and
changes nothing. The first are those the automatic match would take, in the
order it takes them; then comes the one whose TMDB id was typed, then the
others TMDB found, in its order. Without `title` it searches by the name and
year kept of the title's file and by the title and year it has now, and puts
the two together. The kept name is in no answer, no log line and no error.

`minutes` is a movie's length. A search does not say it, so each is asked for by
its id, five at a time and five seconds for all; one that has not come by then is
null. `posterUrl` is TMDB's own address of the picture, 342 wide. `inLibrary` are
the other titles of the catalog with that TMDB id. Without a key it is refused
with `NO_KEY`, and with `ENRICHMENT_UNAVAILABLE` where TMDB does not answer a
search or the searches take longer than 20 seconds in all; an item that is no movie and no series with `MOVIE_OR_SERIES_ONLY`.

### Described by hand

`describeByHand(id, on: true)` is for a title TMDB does not have. `Item.match` is
`BY_HAND` then, an episode's with its series', and its `tmdb` step is
`not_applicable`. The match the title had goes in the same transaction, with all
it gave, as in an identify to one that has nothing; what an admin set, what a
file beside the title gives and what the video holds stay. A title and a year the
match gave become what the file's name says; a title no file names keeps its own.

Nothing but a match by hand matches it from there on: not the sweep, `enrichOne`,
`retryNotFound`, a change list, a retry, a hand-over or an id of a details file.
A look-up that was under way writes nothing. `identify` still matches it, an
admin's and an automation's, and the match it makes ends it, in the database:
`described` on the title's match is emptied by the trigger that counts matches
(`db/migrations/093_described_by_hand.sql`), so a server from before does it too.
Such a server does not know the mark otherwise: one that still runs beside may
match the title. It stays described by hand then, reads `BY_HAND`, and
`describeByHand` off and on takes that match away.

`describeByHand(id, on: false)` leaves the title not matched, for the sweep.

### Matches to check

A row is kept of each movie's and series' match (migration 090), gone with the
title: a `revision`, who made it (`ADMIN`, `AUTOMATION`, `ENRICHMENT`) and
when, the match's own length and year, and the name and year the title was
searched by. A new match is the first TMDB id a title gets, another one, and
every identify by an admin that leaves it with one, also with one the title was
handed over with while it ran; a refresh that finds the same id renews what is
known of it and no more. `Item.matchCheck` says what
speaks against it, and `matchChecks(first, after)` lists the titles something
speaks against or people say are the wrong one (`zae catalog checks`), those the
most say it of first, then the most signs:

- `LENGTH`, of a movie: its file and the match are more than five minutes apart
  and more than a tenth of the match's length;
- `YEAR`: the year searched and the match's are more than one apart;
- `NAME`: the name searched is neither the match's title nor its original title,
  compared without case, accents, punctuation, spaces and a leading article,
  one behind a comma too. A year after a name that is the one searched for or
  the match's own counts for nothing, ø, æ, đ, ł, ß and the like are the
  letters they are written with where they are not at hand, German umlauts may
  be spelled out, and `&` stands for "and", "und" and "et". An admin's match is
  not listed for its name alone.

The name searched came from a file and is in no answer, log line or record:
`nameDiffers` says that it does not match. It is read before a match first
writes the title, cleaned as for a search, and not kept where it still holds a
word of a release's description; a word that titles have too, a language's for
one, counts only where another word of a release stands beside it. A title
matched before the table has revision 1 and no name; its row is made as the
service starts, at every start for any title that has an id and none. A title
given another file keeps its match and forgets the name and year searched.

### Answers to a match

An admin says one of four things of the match they see, each with what they saw
(`matchCheck.seen`):

| What | Call |
|---|---|
| it is another movie or series | `identify(id, tmdbId, seen)` |
| the file is another movie than the one it was matched to | `identify(id, tmdbId, seen, fileWrong: true)`, or `deleteItem(id, seen, fileWrong: true)` |
| the file is a part of it | `answerMatch(id, seen, answer: PART)` |
| it is right | `answerMatch(id, seen, answer: RIGHT)` |

`describeByHand(id, on, seen)` takes it, too. `seen` is a digest of all that the
admin decides by (`katalog_match_seen`): which match it is, the last answer and
when it was given, whether the title is described by hand, and the row, the size
and the time of each file the title has, of an episode its own files with its
series' match. It is compared in the transaction that writes, with the match's row
held, right before the first write. Where any of it is another by now nothing
changes, neither a row nor a file, and the call is refused with `MATCH_CHANGED`; a
file that only moved is the same. A call that names none goes on as before, but for
`fileWrong`, which needs it (`SEEN_NEEDED`), and a file (`NO_FILE`). A title without
a match has no `matchCheck`, and so nothing to name. Whatever says that a file is
wrong, and every `answerMatch`, is refused to an automation (`ADMIN_ONLY`).

An answer is kept with the match and the files it was given to
(`db/migrations/094_match_answers.sql`) and says something for as long as both are
the same: `matchCheck.answer` has it, and `matchChecks` leaves the title out. With
another match, the same one made again included, or another file it says nothing;
its row stays until the next answer or the title's end. A file that moves, is taken
into the library, packaged, or deleted once it is packaged is the same file. Who
answered is not kept. An episode's `matchCheck` is its series' match, by its
revision, with the episode's own answer and no signs; the answer is of its season
and episode number, too. An episode without them takes `RIGHT` alone: what else is
said of a file names what is missing by them.

### How many say a title is the wrong one

People tell chino-api that a title is another movie or series than its page says.
chino-api keeps who said it and tells the catalog the number alone, whole each
time: `matchCheck.viewers`, 0 where nobody does. `matchChecks` lists those the
most people say it of first, then those with the most signs, then the match made
last; a title without a sign and an episode are listed while somebody says it, and
a title that was answered comes back with the first who says it since. A cursor of
the release before goes on.

    PUT /api/library/items/{id}/wrong
    {"count": 2, "of": "<id>", "revision": 3, "at": "2026-01-02T03:04:05.123456Z", "seq": 7}

`of`, `revision` and `at` are the match the number is of and its last answer
(`katalog_match_said`). `of` is whose match it is: the title's own id, an episode's
its series', empty for an episode of no series. `at` is null where nobody
answered, and stays where the title gets another file. A title described by hand is
answered at that time. The number counts only while all three are the title's
(`db/migrations/095_wrong_counts.sql`): an answer, a new match and another series
end it with their own commit, also one of a server of the release before, and
nobody puts it to 0. The same answer again gets a new time where somebody said it
since.

It also counts only for a day after it was told. chino-api tells each number once
an hour, and the same one again only renews its time. So a number that chino-api
knows nothing of, after either database was put back to an earlier state, ends
within a day, and any other then takes its place, whatever its `seq`.

| Answer | |
|---|---|
| 204 | it is the title's number |
| 400 `BAD_REQUEST` | the body is none, `count` is over 1,000,000, or `seq` over 2^53 |
| 401 `NOT_SIGNED` | the signature is missing, wrong, or more than five minutes off |
| 404 `NOT_FOUND` | there is no movie, series or episode of this id |
| 409 `MATCH_CHANGED` | the title has another match or answer: `of`, `revision` and `at` as they are now |
| 409 `NUMBER_OLDER` | the title has a number with a higher `seq`: that one is `seq` |
| 503 `CATALOG_BUSY` | others held the title; again later |
| 503 `OFF` | there is no key, or migration 095 is missing |

`seq` is chino-api's own order of a title's numbers, so that a request that comes
late, or twice, changes nothing. `GET /api/library/wrong` answers 200 where the
numbers are taken.

Both routes take chino-api's signature and nothing else, no bearer, an admin's
neither. The key is derived (HKDF) from `STREAM_SIGNING_KEY`, which chino-api has as
well, with a label of its own, so that no stream token is a signature and no
signature a stream token; it covers the method, the path, the body and the time
(`internal/auth/wrongsign.go`). chino-stream has the same variable, and so could
tell a wrong number; it could do nothing else with it. Without the variable the
routes are off, and nobody is asked.

### Who holds a match

Whoever holds a match takes the title's row first (a series' before its
episode's), then the rows of its ids, then the match's row (`store.HoldMatch`). A
server of the release before takes the last two the other way round in some of its
writes; what the database gives up for that is done again, three times in all, and
then refused with `CATALOG_BUSY`.

## Replacing a title's file

`replaceSource` gives a movie or an episode another file, its source, and
keeps the title: for a title upgraded to a better file of the same work (a
demo's 320×180 copy to its 1080p original, a copy in another container,
`Film.mp4` to `Film.mkv`). Without it the new file would be a new title at
the next scan, which finds a file's title by its path, and the old title
would be left without its file.

```graphql
mutation {
  replaceSource(itemPath: "/var/lib/katalog/media/BigBuckBunny_320x180.mp4",
                path: "/var/lib/katalog/media/Big Buck Bunny (2008).mov", deleteOldFile: true) {
    itemId oldPath path replaced oldFileDeleted oldFileSuperseded repeated oldSidecars
    reencode { reencoded busy notSent message }
    message
  }
}
```

- **The title** is named one way: `itemId`, or `itemPath`, the path of the
  file replaced, which a demo's reset keeps where it changes ids. It is a
  movie or an episode with a file: a series has none (its episodes are
  replaced each on its own), and a title with two files is named by the one
  replaced. An episode another episode's file covers has no file of its own
  and is refused (`SOURCE_COVERED`, `extensions.itemId` naming the holder,
  whose file it is; see
  [One file, several episodes](#one-file-several-episodes)); the holder is
  refused too while its file covers other episodes (`SOURCE_COVERS`,
  `extensions.itemId` naming it): no replace of a file of several episodes
  is designed yet.
- **`path`** is the new file: an absolute path of an existing video file of
  its own — no link — under the media root or in a folder added to a library,
  never under the package store, never in a folder whose link leads out of
  them, that a scan takes
  for a title's file (not hidden, a video by the scanner's extensions
  `.avi`, `.m4v`, `.mkv`, `.mov`, `.mp4`, `.webm`, and no extra by the
  scanner's convention as it reads with `extras.scan` on), and no file of
  the catalog yet, as written nor as its folders' links lead: another
  title's file, an extra's or, with the v2 layout, an original the library
  keeps is refused, naming it. A path that is the title's file already
  changes nothing (`replaced: false`).
- **What stays**: the title's id and everything that hangs off it, its
  metadata, external ids, artwork, credits, genres, tags, extras and its
  other steps; its package and its subtitles, which play until the new
  package is in place; the languages an admin set for its tracks, which name
  a track by its kind and its place among the source's streams, and so apply
  to the new file's track at that place (one the new file does not have is
  passed over); every mark an admin set by hand (a segment of source
  `manual`), whether or not it fits the new file (with authentication on: see
  below); every record that the title has no mark of a kind; and everything
  kept elsewhere by the title's id, as everyone's progress and ratings. The title is modified (`modifiedAt`, `modifiedBy`).
- **What goes** is what described the old file: the source asset's hash,
  probe (codec, resolution, bit rate, duration), audio and track counts (its
  size is the new file's), the tracks a package reported of the old file and
  the title's diagnostics. The workers report them again of the new file.
- **What was read of the old file** goes too, unless the new file holds what
  the old one held: the title's marks (intro, recap, credits, preview) that no
  admin set, and its chapters. Its analysis steps (`tidb`, `chapter`,
  `chromaprint`, `blackframe`, `silence`, `subtitle`) wait, and the analyzer is
  told to read the new file (`catalog.item.enriched`, not as a retry),
  whether or not the title is encoded again. Until the analyzer reports, the
  title shows nothing that was read of the old file. A `PUT` of segments by
  the workers' service account keeps the marks set by hand: a set of it that
  holds no `manual` entry replaces the others only, and what it sends of a
  kind set by hand is dropped. An administrator's `PUT` is the whole set, so
  a set without a mark set by hand removes it, as `DELETE` does. The
  chapters database adds no mark of a kind set by hand either. Of a kind an
  admin said there is none of, nothing is written (see
  `…/byhand/{kind}`). With
  authentication off (`AUTH_DISABLED=true`) the workers are not told from an
  administrator: the set the analyzer puts for the new file is the whole set,
  and the marks set by hand are removed with it.
- **An analysis that fails holds nothing back.** When the analyzer gives up on
  the new file (`POST /api/analyze/items/{id}/fail`), its analysis steps that
  were still waiting or running fail, and are retried as any failed step is
  (not `skipped`), and a transcode that waits for the analyzer is sent to the
  transcoder at once (`analyzed`). The sweep sends it too, once the analysis
  has ended with the analyzer silent: a step taken for dead, none left to
  retry. The analysis is noted as sent with the replace itself, so one whose
  event never went (the service stopped in between) is taken for failed after
  its step's timeout, and retried. With the sweep off
  (`KATALOG_RETRY_INTERVAL=off`) nothing takes a silent step for failed,
  retries it or sends a transcode left waiting: an admin encodes the title
  again (`reencodeItem`), which takes it once the transcode has waited its
  timeout (6h by default).
- **The same file at another place** keeps its marks, chapters and analysis
  steps. With the library's v2 layout it is told by size and quick hash (a
  hash of the first and last 64 KiB and the size) against what the library
  keeps of the old original's source, the last one once it was retired, also
  when the old file is gone from its place. With the legacy layout the two
  files are compared where they lie, read once, at the replace: a file that
  was moved, the old one gone, counts as another file and is analysed again.
  Only a replace looks: a scan starts no analysis of a title again, whether
  its file was touched, restored, remounted or followed to another path.
- **The subtitle files** beside the old file and named after it stay the
  title's as they are, and the answer counts them (`oldSidecars`). Beside a
  new file of the same name they pair with it as they did; otherwise the next
  scan pairs the files named after the new one, and the packager takes
  subtitle files only from the new file's folder or below it.
- **`deleteOldFile`** (false when omitted), with the legacy layout, deletes
  the old file once the title has the new one: only under the media root or in
  a folder added to a library, and never under the package store, only when no
  title's file or extra is it any more, by its own path or by another that
  leads to it (a linked folder, a link of another name), and the new file does
  not lead to it; the folders it leaves empty go. A second name of its own (a
  hard link) that another title has stays. Where it cannot be told of a file
  of the catalog (links in a circle, a folder that may not be read, a disk
  that is not mounted, or was not while it was asked), or the catalog does not
  answer, the old file stays, and the answer names the place in the way. It
  stays too when the new file is not there any more as the old one is to go. A
  folder that is empty, or a link that leads to no folder, counts as a disk
  that is not mounted: one such place a title's file is recorded in keeps every
  old file until it is put right, or the title removed. So does a file that is
  not there and is recorded outside the media volume and every library's folder,
  as in a folder taken out of its library. An old file whose own folder is
  taken out while the replace runs stays. An old file kept there is taken in as a
  title of its own by the next scan: move it away, or delete it.
- **With the library's v2 layout a replace deletes no file.** The old
  original asked to go is **superseded** (`oldFileSuperseded`, migration
  056): it stays where it lies — in the arrivals, or in its version's folder
  (`versions/<versionId>/original.<ext>`, where every original lies from its
  first version on) — with the version made of it, its source naming the
  source that took its place, so that a wrong file given in its place can be
  taken back; a scan and an ingest take it, and a copy of it, for the
  title's old original, never a title of its own. The retire job retires it
  once the title's master — its complete version made of the latest file
  that took its place — has been complete for `library.superseded.delay` (a
  week) and verifies, and only while what deleting it gives up against the
  master is what the master spec drops by design and lies within
  `library.superseded.accept`, else it waits for an admin's
  `decideSupersededOriginal` (see [The library](#the-library)) — or, when it
  gives up more than the spec drops, for a master that carries it:
  moved into the library's trash,
  `.work/trash/<day>/<sourceId>/`, for `library.trash.grace`, its
  `original-deleted` event recorded when it has a record, its source
  `deleted`. Until then nothing deletes it; while the title holds its
  originals (`holdOriginal`) it stays superseded. Not asked to go, it stays
  a source of the title, as it is. A title whose original is being retired
  is refused (`SOURCE_BUSY`), asked to keep the old file or not. The
  title's folder records a `note` event of what became of the old original,
  by whoever asked the replace, naming its source when its record is there.
- **`reencode`** (true when omitted) encodes the title again from the new
  file, as `reencodeItem` does (see
  [Encoding a title again](#encoding-a-title-again)), and `reencode` is its
  answer. Where the new file is to be analysed, its transcode and package
  follow the analysis: the analyzer tells the transcoder. A title whose
  transcode or package is running is left alone (`busy`): that run is the old
  file's, and what it reports (the probe, the tracks) describes the old file
  until the title is encoded again, which an admin asks once it is done. One
  whose transcode still waits for its worker is `busy` too, and its new file
  waits with it: that run has not begun, and reads the new file. An analysis
  running at the replace may likewise still report what it read of the old
  file; `ifIdle` keeps a replace from meeting one. `false` asks for no
  finished encode again, but does not keep the new file from the transcoder:
  the analyzer passes a title on once it has read it, so a transcode that had
  failed, was waiting or had never run then runs, on the new file.
  Without an event bus or migration 033 nothing is encoded again, and
  `reencode.message` says why.
- **An encode of the old file is not packaged as the new one's.** Where the new
  file holds something else and the transcode is finished but the package is
  not (failed, or waiting for the packager), both wait again, whatever
  `reencode` asks, and `reencode` says so: the encode left for the packager is
  the old file's. A package that is running is left to end.
- **`ifIdle`** (false when omitted) gives the title no file while one of its
  steps that read an original — `chapter`, `chromaprint`, `blackframe`,
  `silence`, `subtitle`, `transcode`, `package`, `takein` — runs or waits
  for its worker within its timeout (a package waiting for a transcode that
  has not finished waits for that one): the replace is refused then
  (`SOURCE_BUSY`), nothing changes and the old file stays for that run, and
  the caller asks again once it is done. Those steps stay locked until the
  replace's transaction ends, so none starts meanwhile. A file the catalog
  does not take is refused as such first, whatever the title does.
- **`key`** (v2 layout), at most 255 characters, tells a replace from
  another, as an addon's id of what it hands over: kept on the new file's
  source, a replace of the title asked again with it changes nothing and
  answers what it did (`repeated: true`, with the title's file and the old
  original it superseded), so that one whose answer was lost is never done
  twice. A repeated answer says what became of that file since
  (`fileState`: `present`, `superseded`, `retiring`, `deleted` — retired, and
  no `path` then — or `removed`), so that an addon finishes its hand-over
  whatever the library did with the file meanwhile.
  `replaceSourceDone(itemId, key)` answers the same without a replace, null
  when no replace of the title was asked with the key: an addon asks it
  before it hands a file over again. Whom `replaceSource` is for may ask it,
  and it is refused as `replaceSource` refuses a key.
- **A refusal** is an error whose `extensions.code` is `NOT_FOUND` (a title
  there is not), `SOURCE_COVERED` (an episode another's file covers),
  `SOURCE_COVERS` (the holder of a file that covers other episodes too),
  `SOURCE_CONFLICT` (the file is another title's, an extra's or an original
  the library keeps, named in `itemId` and `extraId`), `SOURCE_BUSY` (what a
  later ask may not meet: asked with `ifIdle`, a step runs; the title's
  original is being retired; its version is placed and its handover not
  recorded; a file or the library's settings could not be read; migration
  056 is not in place), `FORBIDDEN` (an addon the catalog does not name) or
  `SOURCE_REFUSED`, and nothing changes. The old file's deletion and the
  re-encode never fail the call: the title has its new file whatever they
  do, and `message` says what they did.

Replace a file before a scan meets it: a file a scan took in first is
another title's, and refused. With the library's v2 layout a file handed over
from `.work/replace` — outside the arrivals the scan walks — is taken into
the arrivals by the replace: under the lock a scan and an ingest take on its
name there, held on a connection of its own from before the replace's
transaction until its files are where they go, it is given its name in the
arrivals by a hard link, which fails on a name there already (no file is
ever written over), and its name in `.work/replace` goes once the replace is
committed. A replace that fails before takes its link back; one whose commit
failed is read back, and finished when it went through. One stopped halfway
is finished by the next ask: its link left in the arrivals is taken as it
is, and the name left in `.work/replace` of a file that is the title's
already goes. A scan that meets the file while the replace runs waits for it,
and then finds the title's. The replace waits for the lock 30 seconds at
most, then is refused (`SOURCE_BUSY`), nothing changed; a caller that stops
waiting ends the wait, nothing changed; and the lock is let go once the
files are where they go, before the title is encoded again. On a filesystem
that links no file the file is renamed onto its name in the arrivals, which
an empty file made exclusively takes first: a file another puts there
meanwhile finds the name taken, and is never written over.

Two things a replace does not do. It hands no file over from a
`.work/replace` on another filesystem than the arrivals: a link across two
fails, and the replace is refused (`SOURCE_BUSY`); a deployment keeps both on
the one share. And it is not taken back by the catalog: a wrong file given
in a title's place is undone by an admin while the old original is
superseded — kept with `decideSupersededOriginal` `KEEP`, and given back to
the title by hand.

`replaceSource` is an administrator's and the platform's service
account's, and an addon's whose service account's client the setting
`library.replace.clients` names (the OIDC clients, a token's `azp`, by commas
or spaces; none by default): any other addon is refused (`FORBIDDEN`),
whatever its role. It is the one field besides `triggerScan` a deployment's
Job may ask and the one an addon may (see [Who may do what](#who-may-do-what)):
a seed Job gives a title its better file with the service account, then
deletes the old file itself; an addon that grabbed a better file of a title
the library holds for an admin who asked it hands it over with its own
service account, from `.work/replace`, with `deleteOldFile: true`,
`ifIdle: true` and its key. `deleteOldFile: true` is an administrator's or
such an addon's: the platform's service account, which every worker and Job
mints its tokens with, may move a title onto a file, never have the catalog
delete one. An addon may, as it carries out what an admin asked it, long
after the admin's own token ran out; the old original goes only once the
title's new version is verified, and lies in the library's trash for its
grace after, so a wrong replace can be undone. Every replace is logged when
it begins and when it ends, whatever it comes to, with who asked it — the
token's subject, the client it was issued to and whether it is an admin, the
platform's service account or an addon —, the title, its old and new file,
what was asked, and the outcome; one the resolver refuses before (a caller
who may not ask it) is logged too:

```
replaceSource asked by <subject> (client <client>, an addon (zaentrum-addon)): item <id>, new file <path>,
  deleteOldFile true, reencode true, ifIdle true, key <key>: begun
replaceSource asked by <subject> (client <client>, an addon (zaentrum-addon)): item <id> ("<title>", movie),
  old file <path>, new file <path>, deleteOldFile true, reencode true, ifIdle true: replaced: <what it did>
```

A scan that meets a file while a replace or an ingest gives a title it waits
for that: it records a new title of a file only under the lock both take on
the path, reading the path again under it, and the file: one gone meanwhile
(a replace that failed handed it back), one that is no file of its own, and
with the v2 layout one the library has as an original now or of another
size than the scan met make no title; the next scan sees what is there.

## Ratings

Kids' accounts are capped at an age, the `max_rating` claim of their access
token: katalog-api leaves every title rated above the cap out of what it
serves them, chino-api answers 404 for one asked for by id, and this service
answers its artwork, playback and subtitle routes as for a title there is not
(see [Who may do what](#who-may-do-what)).

A title's rating comes from TMDB. Enriching a movie reads its release dates
(`GET /movie/{id}/release_dates`): its certifications in a country are those
of its theatrical (type 3) and digital (type 4) releases there. Enriching a
series reads its content ratings (`GET /tv/{id}/content_ratings`). The
countries asked are the setting `ratings.countries`, ISO 3166-1 alpha-2 codes
separated by commas, in order (`CH,DE,US` when it names none): the first
country with a certification the table rates wins, and of its certifications
the strictest. The title keeps the certification as TMDB gives it, the
country and the minimum age it means; none of them when no country of the
list rates it. TMDB failing keeps the rating a title had, and no movie becomes
[another one](#identify) before its rating was answered for. `metadataLocked`
does not stop it; an admin rates a title by hand with `setMinAgeOverride`,
whose age wins over TMDB's, and a series' over its episodes' (one with its
own override keeps it). An episode is rated as its series. Identify, the
change lists and `backfillRatings` (the titles TMDB was never read for, or
with `all` every one) rate as enrichment does.

The table (`internal/ratings`) says what each certification means in years,
for the countries TMDB lists certifications of (AU, BR, CA, CH, DE, DK, ES,
FI, FR, GB, IE, IT, JP, KR, LU, MX, NL, NO, NZ, PT, RU, SE, SG, US), films and
series alike, and it is conservative: an age a certification names is that
age; one that admits younger children only with an adult (12A, 15A, 14A,
PG12) is the age it names; parental guidance without an age is the age the
board names for it, else 10; restricted, refused and banned titles are 18.
Not rated (NR) and exemptions are no rating, and the next country is asked.

| Board | Certification → minimum age |
|---|---|
| FSK (DE) | 0 → 0, 6 → 6, 12 → 12, 16 → 16, 18 → 18 |
| Switzerland (CH) | 0, 6, 8, 10, 12, 14, 16, 18 → the age |
| MPA (US films) | G → 0, PG → 10, PG-13 → 13, R → 17, NC-17 → 18 |
| TV Parental Guidelines (US series) | TV-Y → 0, TV-Y7 → 7, TV-G → 0, TV-PG → 10, TV-14 → 14, TV-MA → 17 |
| BBFC (GB) | U → 0, PG → 8, 12 and 12A → 12, 15 → 15, 18 and R18 → 18 |

The rest of the table is in `internal/ratings/ratings.go`, each row with its
test. `ratings.unrated_for_capped` (`hide`, the default, or `show`) says
whether a capped viewer is served the titles nothing rates; katalog-api and
this service read it from the settings.

## The pipeline heals itself

A step that fails is retried: the event that triggers its worker is sent
again — `discovered` for `tmdb` (the enricher) and the `scan` step (the item's
pipeline from its start), `enriched` for the analyzer's passes, `analyzed` for
`transcode`, `transcoded` for `package` and `takein` — one event per item and
worker. Each worker passes the chain on, and its own guard skips work that is
done.

- **Backoff and attempts.** A failure is retried after `KATALOG_RETRY_BACKOFF`
  (1m), doubled with every failure in a row, at most
  `KATALOG_RETRY_BACKOFF_MAX` (1h), until the step has run
  `KATALOG_RETRY_MAX_ATTEMPTS` (3) times in a row; then it stays failed for an
  admin. A step records its failures in a row, its last error (at most 500
  characters, credentials redacted: a URL's user and password, tokens and
  keys in a query, bearers, JWTs, passwords written out) and its next retry.
- **The reaper.** A step in progress whose worker has been silent for longer
  than the step's timeout, or one sent again that no worker started within
  it, is taken for a failed run and retried the same way. A step is timed
  from its worker's last word (a worker that reports in progress again keeps
  it alive); the timeouts are 15m for `scan` and `tmdb`, 2h for the
  analyzer's passes, `package` and `takein`, 6h for `transcode`
  (`KATALOG_STEP_TIMEOUTS`).
- **No step runs twice.** A retry claims its step in the database before it
  sends anything, in one statement whose rows only one caller gets, so two
  instances, or an admin and the sweep, never send a step's retry twice, and
  a retry asked while one waits is refused. A step in progress or waiting for
  its worker within its timeout is left alone. `done`, `not_applicable` and
  `skipped` are terminal: nothing retries them.
- **By hand.** `retryStep(itemId, step)` retries a failed step (with or
  without attempts left) or a silent one now, its failures afresh;
  `retryFailed(step)` every failed step. The result says why a step was left
  alone. An id that is no title's is refused by `retryStep` (`NOT_FOUND`).
- **Runs.** A step counts the runs it started (`attempts`): one more each
  time it turns in progress, and one for its worker's first report of it. A
  worker saying in progress again (the analyzer's heartbeat), a run's end
  and a failure reported again count nothing, and a step only enqueued
  (pending) has run none.
- An event that could not be sent puts its steps back, failed; the sweep
  sends it again a backoff later. Every `KATALOG_RETRY_INTERVAL` (30s) the
  sweep reaps and sends what is due; without an event bus or migration 033
  nothing is retried, and the overview says why.
- **A retry asked for and not sent** (`retryStep`, `retryFailed`, an
  automation's) does not end a step. One that had ended stays ended, and no
  fact is written of it again. One that had not keeps the retry it had, or,
  silent or waiting, gets one a backoff later, also where an admin or an
  automation asked. With automatic retries off it ends failed, and its fact
  says so.
- **A series' reset.** The analyzer's reset of a series sends each episode
  it reset to the analyzer (`enriched`, marked as a retry), and notes its
  steps as sent once the event is. The sweep sends what was left unsent: an
  analyzer step of an episode that ran before (`attempts`), waiting and never
  sent for 6 hours, 200 steps a pass; that takes in the series reset by a
  version that sent nothing. Without a sweep, reset such a series again.
- **A transcode that waits for the analyzer.** A title given another file has
  its transcode and package wait until the analyzer has read it. They do not
  wait for that to succeed: the transcode is sent when the analyzer gives up,
  and by the sweep when the analyzer went silent and no step is left to retry
  (see [Replacing a title's file](#replacing-a-titles-file)).
- **Extras.** The sweep heals a title's extras by the same policy, each a
  chain of its own (see [Extras](#extras)); migration 033 is the steps', so
  it does whatever the steps' retries can.

### Encoding a title again

`reencodeItem(id)` encodes a title again with the pipeline's current
settings: the transcoder's ladder and encoder (its `LADDER` and `ENCODER`,
set per instance), then the packager's. A new ladder reaches only the titles
encoded after it; this is how a title that finished gets it. It takes a
movie or an episode with a file (a primary asset), or a series, whose
episodes with a file (under it or under a season of it) it encodes again
each as a title of its own.

- **What it answers.** How many titles it looked at, encoded again, left
  alone and could not send, the server's sentence, and `outcome`: `started`,
  `partly` (some encoded again, others left alone or not sent) or `none`.
- **What it does.** The title's `transcode` and `package` wait for their
  workers afresh, as a reset leaves a step (failures in a row and retries
  cleared; attempts and the last error kept), and the transcoder is sent
  `analyzed`, not marked as a retry: its guard finds the step waiting and
  runs it, and the packager follows once the transcode is done. A step the
  title lacks is added. The transcode is noted as sent, so the reaper heals
  a start that never comes; the package's trigger is the transcoder's to
  send, and the package waits for it, not reaped, however long the
  transcode runs.
- **Left alone.** A title whose transcode or package is running (its
  worker heard within the step's timeout), or waiting for its worker within
  it, is left alone: encoding it again would run the step twice. A package
  waiting for a transcode that has not finished waits for that transcode,
  which decides. Each title is reset under the lock of its steps, so two
  re-encodes at once, or a re-encode and the sweep, send it once. The
  answer counts the titles looked at, encoded again, left alone and not
  sent, and says why one was left alone.
- **Not sent.** An event that could not be sent puts the transcode back,
  failed; the sweep sends it again a backoff later.
- **Playback meanwhile.** The current package plays while the transcoder
  encodes (its handoff goes beside the package, not into it) and while the
  packager packages: it builds the new package in the item's `.next/` and
  swaps it in only once it is complete and checked, keeping the old one for a
  grace period. A packaging that fails leaves the old package as it was. A
  viewer mid-film when the swap lands may need to start again where a rung
  was encoded anew (its old init segment no longer matches).

Without an event bus or migration 033 a re-encode is refused, as a retry is.

### The re-encode queue

Many titles are encoded again through the queue, which the sweep sends a
few at a time so the transcoder is not flooded. `POST /api/library/reencode`
(the service account and admins) queues titles by its body, any of them
together, each title once (the compliance report has the titles it finds
processed again by name the same way, see
[Library compliance](#library-compliance)):

- `{"items": ["<itemId>", …]}`: movies and episodes, a series its episodes
  (under it or a season of it), by season and episode;
- `{"held": true}`: every title whose retire is held for its surround (see
  [The library](#the-library)), as the retire job holds it now;
- `{"all": true}`: every packaged movie and episode.

It answers `{"queued", "alreadyQueued", "skipped": [{"itemId", "reason"}]}`:
a title queued already, waiting or sent, stays as it is; one with nothing to
encode (unknown, no file, its original deleted after packaging, no movie,
episode or series) is skipped, saying why, and so is one the compliance
check found the transcoder can't encode (an original without video, or of a
Dolby Vision profile it leaves as it is; see
[Library compliance](#library-compliance)). A body that names none is 400.
`GET /api/library/reencode` answers the queue's titles by state, `{"queued",
"sent", "done", "failed"}`, of those waiting or sent the one queued first and
the one queued last (`"oldest"`, `"newest"`: `{"itemId", "state",
"enqueuedAt"}`, null when none), and `"idle"`, why the sweep sends none now
(left out when it may). Both are 503 without migration 043. The console
reads the same in `processingOverview.reencodeQueue`; an admin clears it
with `clearReencodeQueue(states:)`, by default the titles queued, done and
failed (a title sent is being encoded: clearing it frees its place in
flight, and its encoding goes on).

On each round the sweep ends the titles sent: done once their package is,
failed when their transcode or package failed with no retry left, or the
package was skipped or is not applicable, saying why (a step failed with a
retry scheduled is still being tried). Then it sends the titles queued
first, as reencodeItem sends one:

- `library.reencode.rate` (`4`): titles a pass at most; `0` sends none;
- `library.reencode.inflight` (`4`): no more while this many are sent and
  not done;
- `library.reencode.window` (empty, any time): when, `HH:MM-HH:MM` of the
  service's local time, as `23:00-07:00` across midnight; one that is no
  window sends nothing until it is.

A busy title (its transcode or package running, or waiting for its worker)
stays queued, saying why, and takes no place of the pass: the next one goes.
One whose event could not be sent stays queued too, its transcode failed
with no retry of its own; the queue sends it again on a later pass. One
whose original was retired while it waited fails, and so does one the
compliance check found, since it was queued, that the transcoder can't
encode, saying why as the check does ("Dolby Vision profile 7 needs a
tone-mapping encode."). One instance sends the queue at a time. With no
sweep (`KATALOG_RETRY_INTERVAL` off) or no event bus the queue waits.

### Library compliance

A package made before a rule came keeps what the pipeline did then: a 4K
original's video copied as it was before the transcoder's caps, a source's
surround left out before the packager's 5.1 companion. Nothing packages a
title again by itself. The compliance check holds every movie and episode
with a file or a package (an episode another's file covers is its
holder's) against the rules the workers run with now, keeps what it finds,
and an admin has what it finds processed again through the re-encode
queue.

**The rules.** The transcoder and the packager report the rules they run
with, at their start and every ten minutes, on `PUT
/api/analyze/rules/{worker}` (the service account and admins):

```json
{"version": "3f2a9c1", "rules": {
  "caps": {"movie1080Mbps": 8, "movie2160Mbps": 14, "movieMaxGiB": 15, "episode1080Mbps": 6, "episode2160Mbps": 8},
  "bucket2160": {"minHeight": 2000, "minWidth": 3200},
  "encoder": {"codec": "hevc_nvenc", "preset": "p5", "cq": 23, "maxrate1080Mbps": null, "maxrate2160Mbps": null},
  "ladder": "source:hevc", "extraLadder": "source:hevc",
  "ladderRungs": [{"name": "source", "codec": "hevc", "codecNamed": true, "maxrateBps": null}],
  "rungMaxrateMbps": {"360": {"h264": 0.8, "hevc": 0.6}, ..., "2160": {"h264": 16.0, "hevc": 14.0}},
  "dolbyVision": {"profile5": "reshaped", "profile7": "refused"}}}
```

```json
{"version": "3f2a9c1", "rules": {"surroundAudio": "eac3", "surroundLayout": "5.1", "surroundBitrate": "448k",
  "surroundTracks": "shown", "preferredLanguages": [], "stereoAudio": "aac", "stereoBitrate": "192k",
  "imageSubtitles": ["pgs", "vobsub"]}}
```

Each value is the one the worker runs with (a cap of 0 a rule switched
off; see each worker's README, "Rules report"); the transcoder's
`ladderRungs` are its ladder's rungs in parts, and `rungMaxrateMbps` the
maxrate its planner gives a rung that sets none, by the height of its box
and its codec, which the estimate reads. The packager's `surroundTracks`
says which tracks get a 5.1 companion: `shown`, those a client is offered
under the catalog's language settings and the default one, and where none
of them is surround, the first surround track, hidden though it is — never
a commentary or an audio description. A packager that doesn't report it is
planned as the check planned it before, but for the table of language codes
it tells a track's language by, which follows the packager's now; one that
reports a value the check doesn't know has `NO_SURROUND` checked of no
title. Its `preferredLanguages` (its `PREFERRED_LANGUAGES`) are the
languages it picks the default track of first; none, as of a packager that
doesn't report them, are the whitelist's in its order. The rules are kept as they
came, and a value the check reads must be of its kind (a cap a number of 0
or more, a bit rate as `448k`): anything else is 400, as is a worker that
reports no rules here (`transcoder` and `packager` do); 503 without
migration 051. It answers `{"worker", "version", "reportedAt", "changed"}`:
`changed` when what the check reads of the rules is not what the worker
reported last (another version, another preset or another extras' ladder
change nothing). A worker meets an older catalog's 404 or 405, says so
once, and goes on.

**What it finds.** A rule whose worker never reported is not checked, and
no default stands in for it: the report says so (`notEvaluated`), and so
it does of a value a report does not give, a rule switched off, a layout
that keeps no records, and records that cannot be read (how many; the log
of the pass names the first of them and why, `compliance: 1 title whose
records can't be read …`).

| Rule | A title breaks it when |
| --- | --- |
| `NOT_PACKAGED` | its original is present, it has no package, and its transcode and its package neither wait nor run ("It has no package, and none is being made."; one taken in without a package: "It was taken in without a package and plays from its original.") |
| `PACKAGING_FAILED` | it has no package, and its transcode or its package failed or was skipped, saying which, and why where the words know the worker's reason ("The transcoder failed.", its detail "ffmpeg exited 1"; "The transcoder left it as it is: Dolby Vision profile 7 needs a tone-mapping encode."; "The packager failed, and tries again by itself." while a retry is really scheduled), or its file is a disc image ("Its file is a disc image, which the transcoder doesn’t encode.") |
| `OVER_BITRATE_CAP` | its package's video is above the bit rate the transcoder encodes a title of its kind and bucket at, while the cap of them holds: its override (`NVENC_MAXRATE_1080P_MBPS`, `NVENC_MAXRATE_2160P_MBPS`) where one is set, else the cap ("The video runs at 73 Mbit/s, above the 14 Mbit/s the transcoder allows for a 2160p movie."); a browser-friendly H.264 video copied as it is, which today's transcoder copies again whatever its bit rate (an H.264 rung at the original's size does, and so does a CPU transcoder's rung whose codec the ladder leaves to the default), breaks no cap |
| `OVER_SIZE_CAP` | a movie's original is larger than `movieMaxGiB`, and its package copies its video as it is, such an H.264 copy as above aside ("The original is larger than the 16.1 GB the transcoder allows for a movie, and the package copied its video.") |
| `NO_SURROUND` | the packager makes a surround track, the package lacks the surround its original had, as the retire job holds an original for it, and processing it again makes the original a 5.1 companion (see the estimate's audio below): not where its record lists no track of more than two channels but commentaries, nor, of a packager that makes its companions of the tracks shown, but commentaries and audio descriptions — the retire job keeps such an original all the same; one whose only surround tracks the language settings hide gets one ("The package has 2 audio channels, and the original has 8. The 5.1 E-AC-3 track the packager makes is missing.") |
| `IMAGE_SUBTITLES_MISSING` | the original has image subtitles of a form the packager keeps, and the package has none of them in their language; VobSub only of a Matroska original, the only one the packager extracts it of ("The original’s PGS subtitles in German and Portuguese (Brazil), and its VobSub subtitles in Italian, are missing from the package. The packager keeps PGS and VobSub subtitles.") |
| `VIDEO_NOT_HEVC` | the package's video is not HEVC (`hev1`, `hvc1`) where the transcoder's rules make every package HEVC: its ladder names the source rung's codec, or its encoder is no CPU one ("The video is H.264, and the transcoder makes every video HEVC.", its detail the codec, "avc1.640028") |

The cap bucket is the transcoder's: 2160 from `minHeight` lines tall or
`minWidth` wide, of the source's tallest and widest video stream (cover art
aside), as its record lists them. The video's bit rate is measured by the
most reliable record there is: the package's top rendition's `bitrateBps`,
what the packager measured of the video it packaged (its segments' sizes
over their durations, the stream alone); for a video copied without it, the
bit rate the source record gives the stream copied; else the package's size
over its duration less its audio, which errs high. The packaged playback
row's bit rate is none of them: it is the master playlist's peak, the
video's peaks and the audio together. A video within 3% of its limit is
within it, and an encode whose transcode says it was capped at the limit
(`maxrate=` in its details) is never above it: an encode capped so is
within it on average; the row's `bitrateCap` is that limit. Whether the
video was copied is the top rendition's
`encoder` (`copy`, else the encoder that made it), else the transcode's
status (not applicable: nothing was encoded). With the library's legacy
layout, which keeps no records, the bit rate, surround and image subtitles
are not checked.

A rule in force that the check can't hold a packaged title against, for
want of what the rule takes of it, is no rule the title keeps:
`OVER_BITRATE_CAP` where the cap of its kind and bucket isn't reported, of a
title with no bucket while a cap is, or of one whose video's bit rate no
record gives under a cap above 0 (a browser-friendly H.264 copy the
transcoder keeps is held to none); `OVER_SIZE_CAP` of a movie where the file
size cap isn't reported, whose original's size isn't known, or whose
original is larger and whether its package copied the video isn't;
`VIDEO_NOT_HEVC` where the renditions aren't reported, or every video is
HEVC and the package's codec isn't known; `NO_SURROUND` where the surround
track isn't reported, or the packager makes one and an essence isn't there
or it reports the tracks it makes one of in words the check doesn't know;
`IMAGE_SUBTITLES_MISSING` where the image subtitles kept aren't reported, or
some are and a record isn't there. Its row keeps those rules
(`uncheckedrules`, in the order of the table), and such a title is not
within every rule when an admin's list asks before it retires its original
(see [Retiring the originals of a list](#retiring-the-originals-of-a-list)).

Each title has `originalBytes`, `packageBytes` and `estimatedBytes`, an
estimate of its package once it is processed again, as accurate as its
records allow, and no bound: what today's transcoder and packager make of
its original (processing a title again runs both: the queue resets its
transcode and its package), for the title's duration (its package's
record's, else its original's record's, else its packaged row's, else its
file's own, and only then the reference database's runtime):

- the video of every rung of the transcoder's ladder (`ladderRungs`, else
  its `ladder`), as its planner plans it: never upscaled; at the original's
  size its video copied, at its own bit rate, where the planner copies
  (HEVC every decoder plays that breaks no cap, for an HEVC rung;
  browser-friendly H.264 for an H.264 rung, and for an HEVC one whose codec
  the ladder leaves to the default on a CPU transcoder); any other rung an
  encode at its maxrate: the rung's own, else for a scaled rung the
  planner's table (`rungMaxrateMbps`), else at the original's size the
  override or the cap of its kind and bucket (HEVC) or the table (H.264).
  An encode at the original's size at the maxrate the package's own encode
  ran at (its transcode's `maxrate=`) is about that encode again, its
  measured bit rate; at another maxrate it is today's. Two rungs of one size
  and codec count once;
- the audio the packager makes of it: a stereo rendition of every audio
  track of the original, whatever its language, at its stereo bit rate (its
  language whitelist and `keep_original_if_single` only say which of them
  the player lists: the packager never drops a track), and a 5.1 companion
  of the first track of more than two channels of each language that the
  packager makes one of: the track itself, at its own bit rate (its
  record's, else that of the package's companion of its language), where
  it is a 5.1 of the companion's codec, else an encode at its surround bit
  rate. Of a packager that makes them of the tracks shown (`surroundTracks:
  shown`), a companion is made of a track for the film — no commentary and
  no audio description, as the record logic reads them (its disposition,
  else its title: "Director's Commentary" and "Comentario" are
  commentaries, "No commentary" and "Kommentarlos" are not, "No-spoiler
  commentary" is one) — that the catalog's language settings show, as the
  packager reads them (`packager.language_whitelist`, its tracks of no
  language always shown, all of a title of a single language the whitelist
  hides while `packager.keep_original_if_single` holds), or that is the
  default one (of the first language the packager prefers that has a track
  — its `preferredLanguages`, else the whitelist's in its order — else of
  them all: shown first, for the film first, flagged default first, then
  the first); where none of them is surround, of the first track for the
  film of more than two channels, hidden though it is, so that a title whose
  only surround tracks are hidden keeps a 5.1; else a track they hide gets
  its stereo rendition alone. A packager that doesn't report which tracks
  get one is planned as the check planned it before, a hidden track's
  companion too. The transcoder's encode carries every audio track of the
  original as it is.
  The tracks are counted off the original's record
  (`sources/<id>/source.json`: its audio streams, each in the language an
  admin set for it, which the packager takes over the file's), else off the
  package's record (its renditions), else as one stereo rendition and, when
  the original had surround or its record doesn't say, a companion;
- what the package holds beside its renditions, which processing makes
  again (its subtitles, its trickplay pictures, its playlists): its record's
  `sizeBytes` less what its renditions' measured bit rates make over its
  duration.

The image subtitles processing adds to a package are not counted: an
original's record gives no size of a subtitle track. A title has no
estimate where its records don't tell: a worker that never reported, no
duration, a rung whose maxrate neither its ladder nor the transcoder's
table gives (a transcoder that reports no `rungMaxrateMbps`), an HEVC
encode at the original's size of neither a cap nor an override, or a bit
rate no record gives.

A title that processing again can't help has no estimate either, is no
queueable one (and the queue skips it when a request names it), and
says why as the clause the console says after a colon (`reworkBlocked`,
"its original was deleted after packaging"): as the
queue would skip it (its original deleted after packaging or being deleted,
no file, a disc image), or as the transcoder is certain to refuse it again,
which its original's record (`sources/<id>/source.json`: its streams, its
video's `hdr.dolbyVision.profile`) or its failed step tells, and the
transcoder's report of what it can do now (`dolbyVision`): an original with
no video but cover art ("the original has no video"), Dolby Vision profile
7, which it never plans, or a base layer of compatibility 0 its step says
it refused ("Dolby Vision profile 7 needs a tone-mapping encode"), and
profile 5 only while the transcoder reports it can't reshape it (a
transcoder that doesn't report it is taken to reshape it). When the facts are in doubt
(a record never probed, a profile the transcoder reports nothing of), the
title is offered.

**The words.** Every text the check writes for the report (a finding's
`text`, `measured` and `limit`, `notEvaluated`, `queueReason`,
`reworkBlocked`, the rules panel's labels and values, the mutations' texts
and the reason of each title they skipped) is in sentence case, with the
typographic apostrophe ("can’t"), and gives the reason, never an
instruction: a skip's reason and a row's `reworkBlocked` are the clause the
console says after a colon ("1 title wasn’t queued: its file is a disc
image, which the transcoder doesn’t encode."), a toast has no full stop, and
the rest are sentences. A format's or a codec's name keeps its hyphens on
one line, no-break ones ("E‑AC‑3", "MPEG‑4").
A title's file is its original, never its source; a height has its p
("2160p"); a bit rate is two words. What a tool said is never in a text
but in a detail: a finding's `detail` (an exit code, "ffmpeg exited 1"; a
codec id, "avc1.640028"), a row's `queueDetail` (what a worker said, when
its worker last reported, an event) and a rule's `detail` (its
configuration as reported, "source:hevc"); a worker's reason the words
know is said in the reader's words ("Dolby Vision profile 7 needs a
tone-mapping encode"), and a failed step says it is tried again only while
a retry is really scheduled: its next retry set, and the sweep that sends
it running (`KATALOG_RETRY_INTERVAL`). A limit is the one its worker
reports, read when the text is written and named by the worker that
allows it ("the 14 Mbit/s the transcoder allows for a 2160p movie"): no
number is typed into a text. Sizes are written as the clients write them,
in decimal units, GB with one decimal and no trailing zero from 1 GB up and
MB below it ("58.8 GB", "820 MB"), so a file size reported as 15 GiB reads
16.1 GB; bit rates in Mbit/s, kbit/s below one; a no-break space keeps a
number on the line of its unit. A size the row's columns show is not said
again (a movie's original too large is its `originalBytes`, and the finding
has no `measured`), a bit rate read off the package's size is "about" one,
languages are named in English, with the region or the script a stream's
tag names in brackets ("German", "Portuguese (Brazil)", "Chinese
(Simplified)"), and what the queue does to a title is to process it
again. The words are part of the check's version,
which each row's hash of its rules holds, so new words check every title
again. `go test ./internal/compliance -run TestTheServerTexts` with
`COMPLIANCE_TEXTS` set to a file writes every text there with real values,
for a review of the words.

**When it looks.** The check reads the catalog's tables and, with the v2
layout, the small records of a title's version and its original
(`versions/<id>/package.json`, `sources/<id>/source.json`; of a title never
packaged, the record of the original the library recorded), never a media
file, nor a record larger than 4 MiB, which it counts among those that
can't be read; `compliance.readers` at a time, two hundred titles a batch,
in one instance at a time (an advisory lock). What it finds is kept
(migration 051), and the report reads that; so are the facts it read of a
title's records, with which records they are (its version's and its
original's ids, and when each last changed). It reads a title's records
again only once its version or its original changed, its package completed
or a step of it ended; a check against rules that changed, the nightly one
and a refresh check from the facts it keeps, so that the reports of rules
a rollout makes cost at most one read of the library. A pass in the
background checks, every minute, the titles that need it: every title when
none was checked (at the first start), every title once a night (after
`compliance.nightly` of the service's local time, by the database's
clock), every title checked against rules that changed since (each row
keeps the hash of the rules it was checked against, with the layout and,
of a packager that makes its 5.1 companions of the tracks shown, the
language settings it reads them by), a
title the catalog gained, a title whose package completed or whose
transcode, package or take-in ended (packaging-complete and the step routes
mark it), a title whose re-encode in the queue is done or failed, and the
titles of a kind an admin asks for (`refreshCompliance`); its log says how
many records it read. A title that is no title to check any more (deleted,
covered by another's file, with neither file nor package) leaves the
report.

The check's settings are the catalog's (`com_nalet_katalog_settings`, an
admin's to set), read on every pass:

- `compliance.pass` (`on`): `off` stops the background pass; the report
  keeps what it found, and the titles to check wait;
- `compliance.readers` (`4`): how many records the pass reads at once, 1 to
  64;
- `compliance.nightly` (`03:00`): when every title is checked again each
  day, `HH:MM` of the service's local time, from the facts kept, or `off`.

A value that can't be read is said in the log, once while it holds, and the
default stands.

**GraphQL** (admins):

- `pipelineRules` — each worker's last report: its version, when, and
  each rule a row of the rules panel (`{key, label, value, detail}`):
  "Video bit rate, 2160p movies", "at most 14 Mbit/s" (a limit of 0 "any");
  "File size, movies", "at most 16.1 GB (15 GiB)"; "Renditions", the
  ladder in words, "one, at the original’s size, in HEVC", its spec the
  detail, with the transcoder's table of rung maxrates as it reports it
  (`source:hevc; rungMaxrateMbps={"360":{"h264":0.8,"hevc":0.6},…}`), and
  after it a row of each rung of the ladder that reads its maxrate off the
  table, "Video bit rate, 720p rung", "at most 3 Mbit/s" (none of a ladder
  at the original's size alone, or of a rung that sets its own maxrate,
  which the ladder's words say); "Surround track", "5.1 E-AC-3, 448 kbit/s";
  "Surround track of", "the tracks the language settings show, and the
  default one; where none of them is surround, the first surround track";
  "Default audio language", "Japanese, then English" (of none, "those the
  language settings name, in their order"); "Stereo track",
  "AAC, 192 kbit/s" (the codec where the packager reports it); the
  configuration as reported the detail where the value says it in words.
- `libraryCompliance(kind, rules, search, first, after, sort, descending)`
  — a page of the titles that break a rule (any of `rules` when given), of
  `kind`, whose title or series' title holds `search`, sorted by `sort`:
  `PACKAGE_SIZE` (the default; then the original's size), `ORIGINAL_SIZE`
  (then the package's), `SAVING` (the package's size less its estimate),
  `VIDEO_BITRATE` or `TITLE` (an episode by its series' title, its season
  and its number), `descending` (the default) or not, a title without the
  key last either way and a tie by the title's id: `first` (100, at most
  500) after the cursor `after` (the last page's `nextCursor`, of the same
  sort and direction; one of another is refused). Each row has its findings
  (`{rule, text, measured, limit, detail}`), their rules by the names the
  view rules gives them, each once and in its order (`ruleTags`, "bit rate >
  cap"), which `zae catalog rules` prints as its column rules, sizes, its place in the
  re-encode queue (`queued`, `sent`, `done` or `failed`, why in words,
  `queueReason`, "It is waiting in the queue." of a title queued and not
  yet sent that nothing else holds, and that reason's technical part,
  `queueDetail`), when it
  was checked, and the columns of a technical report, as the check measured
  them: `resolution` ("3840×2160") and `videoCodec` ("HEVC", "H.264") of
  the package's video, else the original's; `videoBitrate` (bit/s, as
  `OVER_BITRATE_CAP` measures it; of a title without a package, its
  original's file over its duration) and `videoBitrateEstimated`, true
  when it was read off a size and a duration; `bitrateCap` (bit/s, of its
  kind and bucket) and `sizeCap` (bytes, a movie's file), null where the
  transcoder reports none or allows any; `durationSeconds`;
  `packageAudio` and `originalAudio`, of their records ("5.1 E‑AC‑3 + 2.0
  AAC", "7.1 TrueHD"), null without one; and `outcome`, what processing it
  again does: `BLOCKED` when that can't help (`reworkBlocked`),
  `FIRST_PACKAGE` for a title never packaged (or whose packaging failed,
  and that has no package), `REENCODE` over a cap or not HEVC, `REPACKAGE`
  for a track missing (or a packaging that failed, of a title with a
  package), null for none of them. `total` counts the titles the whole
  filter (`kind`, `rules`, `search`) matches, and `matching` sums them up,
  every one of them and not only the page's (`{titles, originalBytes,
  packageBytes, estimatedBytes, withoutEstimate, fingerprint}`): the size
  of their originals, and of those with an estimate the size of their
  packages now and the estimate, so that the two compare the same titles,
  `withoutEstimate` counting those left out of both; `fingerprint` names
  the titles, whatever their order (a hash of their ids, the same while
  they are the same titles). `checkedTitles` counts the titles of `kind`
  and `search` the check has checked, whether they break a rule or not
  ("281 titles checked"); `summary`, for every rule, those of `kind` and
  `search` that break it, whatever `rules` asks, and of the same titles
  with an estimate the size of their packages and the estimate
  (`withoutEstimate` those left out), and `evaluated`, whether the rule is
  checked under the rules as reported: false where no title is held against
  it, as `notEvaluated` says (a worker that never reported, a report that
  gives no limit of it or switches every one off, `VIDEO_NOT_HEVC` on
  libx265 with its default ladder, the older layout), so that its 0 titles
  don't read as none breaking it; `evaluatedAt` is the oldest check of
  those (null when none was checked), `evaluating` whether a pass runs,
  `pending` how many titles wait for the next one; `queueable` sums up the
  titles of `matching` that a request to process them again queues, as
  `matching` does, what `queueReworkMatching` queues: none waiting or sent
  in the re-encode queue (which keeps such a title as it is; one done or
  failed there is queued again), and none that processing again can't help
  (`reworkBlocked`, which the queue skips); `queue` counts the re-encode
  queue, all its titles, by state (`{queued, processing, processed,
  failed}`: a title sent is processing, one done processed). `processing`
  says how processing a title again goes now, from the settings as they
  are set, for the console's confirm: `originals`, what becomes of a
  title's original once its new version is complete (`library.originals`:
  `keep`, or `delete-after-package`), `inflight`, how many titles the
  re-encode queue has encoded at once at most
  (`library.reencode.inflight`), and `window`, when it sends them
  (`library.reencode.window`, each end with the offset from UTC of the
  service's local time, which the queue reads it in:
  "23:00+01:00-07:00+01:00", "01:00Z-06:00Z" in UTC), the last two null
  where they are not set, or set to none.
- `queueRework(items)`, `queueReworkMatching(kind, rules, search,
  expected, fingerprint)` — the titles named, or those the filter matches
  that it queues (`queueable`, exactly: what the console offers is what is
  queued), into the re-encode queue (as `POST /api/library/reencode` with
  `items`: a series is its episodes), which sends them at its pace. A
  request by the filter takes back the `titles` and the `fingerprint` of
  the `queueable` the console offered (`expected`, `fingerprint`), and
  queues nothing when the titles queueable now are not those, saying so
  ("Nothing was queued: the matching titles changed, from 40 to 42."; of
  as many others, "Nothing was queued: the matching titles changed."). It
  counts the titles it matches that are in the queue already, as
  `queueRework` counts them, and names none that processing again can't
  help, which the console never offers. Both answer `{queued, alreadyQueued,
  skipped, skippedTitles, queuedText, alreadyText, notQueuedText,
  message}`, a title waiting or sent already counted in `alreadyQueued`,
  one the queue does not take (not in the catalog, no movie, episode or
  series, a series without episodes, no file, its original deleted after
  packaging, a disc image, an original the check found the transcoder
  can't encode) in `skipped` and, each of them, in
  `skippedTitles` (`{itemId, title, reason}`: the title as a list names it,
  "A Film (1991)" or "A Show · S01E02 · Its Title", an id the catalog
  doesn't hold as it is, and the reason as the queue tells it, in the
  reader's words, "its original was deleted after packaging"). The console
  says it in three texts, each null when it has nothing to say: a toast of
  the titles queued, without a full stop (`queuedText`, "12 titles queued
  to be processed again"), a plain one of those already in the queue
  (`alreadyText`, "3 titles already in the queue"), and a banner line of
  those not queued, with why when they share one ("2 titles weren’t
  queued: their originals were deleted after packaging.") and the reasons
  composed when they don't ("4 titles weren’t queued: the originals of 2
  were deleted after packaging, 1 has no file and 1 is a disc image."), or
  of nothing queued at all ("Nothing was queued: no title was selected.";
  by a filter no title fits any more, "Nothing was queued: no title fits
  the filter anymore.") (`notQueuedText`); `message` is the three in one
  text. A filter whose only title is in the queue says so ("1 title already
  in the queue"), as `queueRework` of it does.
- `refreshCompliance(kind)` — the titles of `kind` (every kind when
  omitted) checked again by the next pass, at once.

**CSV.** `GET /api/manage/compliance.csv?kind=&rules=&search=&sort=&descending=`
(admins, as `libraryCompliance`; the same at `/compliance.csv`, beside
`/query`, so that the console reads it at the base of its GraphQL
endpoint) is the report's rows as a file: every title the filter matches,
not a page, in its order, the filter and the order as GraphQL names their
values (`kind=MOVIE`, `rules=OVER_BITRATE_CAP,NO_SURROUND` or the
parameter repeated, `sort=TITLE`, `descending=false`). It is RFC 4180 (a
header row, each row ended by CRLF, a field quoted where it must be) in
UTF-8, read 500 titles at a time of one snapshot of the catalog (a
read-only transaction at repeatable read), and named by its kind and when
the check found its titles, in UTC (`Content-Disposition`:
`rules-movies-2026-10-26T1343Z.csv`; `rules-all-…` of both kinds). Its
columns are `item_id`, `kind`, `title`, `year`, `series`, `season`,
`episode`, `width`, `height`, `video_codec`, `video_bitrate_bps`,
`bitrate_estimated`, `bitrate_cap_bps`, `size_cap_bytes`, `duration_s`,
`original_bytes`, `package_bytes`, `estimated_bytes`, `package_audio`,
`original_audio`, `rules` (their codes, by `;`), `outcome`,
`blocked_reason` (`reworkBlocked`), `queue` (`QUEUED`, `PROCESSING` or
`NEEDS_ATTENTION`: the title waiting, sent or failed in the re-encode
queue; empty when it is in none of them) and `checked_at` (RFC 3339):
numbers as they are, bytes, bit/s and pixels whole, an empty field for
none, and the no-break hyphens and spaces of the console's texts as plain
ones ("E-AC-3"). A text that begins as a spreadsheet's formula does (`=`, its
full-width form, `+`, `-`, `@`, a tab, a carriage return, a line feed) has a
`'` before it, so that a spreadsheet shows it as text; a number never has. A
filter or an order it doesn't know is 400, and a CSV that can't be read to its
end is cut off, never ended as if it were whole.

The check never queues a title: only these mutations do.

### Lost scans

A scan runs in the process that started it, which writes its end into its
scan job. One that is cut short is failed, and `errorMessage` says how:

- **As the service stops**, it ends the scans it runs, within 5 seconds, each
  failed: `interrupted: the service restarted while the scan ran`.
- **At startup**, for a process that stopped without that, before it starts a
  scan of its own, the service fails every job still running that an earlier
  process of its host ran, and every one that names no runner (older than migration 034): `interrupted: the service
  restarted while the scan ran`. A job another host runs is left alone; its
  process may be alive.
- **The reaper.** A scan gives its job a word while it walks, every 30
  seconds at most (a third of the timeout when that is shorter). A job
  running without a word for longer than the scan's timeout (the `scan`
  step's, 15m, `KATALOG_STEP_TIMEOUTS`) is failed by the sweep: `timed out: no
  word from its scanner for 15m (the scan's timeout)`. A scan is not retried
  by itself, so this needs no event bus; `KATALOG_RETRY_INTERVAL=off` turns
  it off with the rest of the sweep.

A library can be scanned again as soon as its job is failed. The scan that was
taken for lost and still runs stops at its next word: it lists and marks nothing
more, and its job stays failed. What a failed scan did before stays.

A title's source asset keeps what the workers probed it as: the codec and
resolution the transcoder reports in its step's details, the duration the
packager gives in its manifest, the bit rate from size and duration; and the
size its source records once the original is recorded (packaging-complete,
the adopt), which the scanner takes from the file when it measures its quick
hash. A probe that says nothing of a value leaves the value the asset had.
`backfillSourceProbes` fills what the sources probed before lack, from the
catalog's records; `backfillSourceSizes` gives every source asset whose
original is recorded and there the size its source records, where it has
another or none, and answers how many.

## Picture areas

Many sources keep a full frame with a wider picture letterboxed inside it,
black bars baked into the video (a 1920x1080 frame whose picture is
1920x804), or a narrower one pillarboxed. The players fit a title's picture
area to the screen rather than its frame. The analyzer measures it once,
the catalog keeps it (migration 054), and katalog-api answers it in the
playback lookups the stream service makes; the packages stay as they are.
The area is the union of the picture over the whole title, so a film whose
aspect changes keeps the largest, and a bar counts only where it is black
throughout (the analyzer's README says how it is measured).

The analyzer's side, for the service account and admins:

- `PUT /api/picture/items/{id}` (an extra's `/api/picture/extras/{id}`)
  reports a measurement: `{"path", "method", "token", "frame": {"width",
  "height"}, "area": {"x", "y", "width", "height"}, "samples",
  "informative", "durationMs", "seconds", "cpuSeconds", "bytesRead",
  "measuredOn": {"kind", "size"}, "sampling", "video", "decoder",
  "sides"}`, the area the frame itself when there are no bars, in pixels
  from the frame's top left corner; without an area and with `reason`, one
  that could not tell (`unknown`); with `error`, one that could not read
  the file (`failed`); `{"released": true, "token"}` gives a title the
  backfill handed out back unmeasured. `measuredOn` says what was read
  (`original` with its size, or `package`), `sampling`, `video` and
  `decoder` how (kept as they come, in `sampling`). It answers the title's
  area as it is now, 400 for an area outside its frame, a covered episode
  (its holder is measured: it plays its holder's file) or a series, 404
  for no such title. A failure counts and waits its backoff (an hour,
  doubled each time, a week at most), and never replaces an area of what
  the title plays now. A report ends the claim its `token` names and no
  other: the analyzer's pass of a new title reports without one and leaves
  a claim as it is; a run whose lease ended was counted a failure then, and
  its own failure, reported late, is not counted again.
- `GET` of the same answers the title's area and `current`, whether it is
  of what the title plays now; 404 when it has none. The analyzer's pass of
  a new title asks it before it measures, and measures again an area of
  another method than its own.
- `POST /api/picture/claim` `{"worker", "limit", "method"}` hands the
  backfill the titles to measure: `{"items": [{"kind", "id", "itemId",
  "type", "path", "durationMs", "token", "costlyRuns", "last"}],
  "deadline"}`, or none, `"idle"` (why) and `"retryAfterSeconds"`.

All three answer 503 without migration 054. What a measurement is of comes
from its file: in a folder of one of the item's versions, that version and
the original it was made of; else the item's original (its primary asset's
source); of an extra, its package. An area is of what the title plays now
while the title's complete version is that version, or was made of that
original and its package's picture has the original's shape (the measured
frame's display aspect, with the pixel aspect the measurement read, and the
packaged asset's resolution within 1 %: an anamorphic original's area holds
for its package of square pixels, one of another shape is measured again);
without one, while it plays that
original (by its source where both name one, else by its path, and of the
size the asset says) or the package from before the library it was measured
in; an extra's while its package is the one measured (one from before the
library: measured since it was packaged). A title whose file was replaced
has its old area kept and not served, and is measured again.

The backfill hands out the titles without an area of what they play now:
movies, episodes and extras. A movie or an episode is measured
of its original while that is on disk, else of its package (the playlist of
its largest video rendition): an original has a keyframe at its cuts, a
package's encoded rung one every 6 s and none at a cut, of which the
analyzer can't tell an area. The titles that still have their original go
first, so that they are measured before a deletion wave retires it, and of
them first those the analyzer could not tell of their original by an older
method than its own (not those too costly to measure): what a new method
tells better is told the day after their last measurement, not after every
title never measured. Then the titles never measured; then those measured
again: of an older method
than the analyzer's that asks, one it could not tell of 30 days ago (but
not a package it could not tell for its keyframes' gaps, `sampling.doubt`
`gap`, nor a title too costly to measure, `cost`: those answers stay until
the file or the method changes), one a package could not tell while the
original is there, one whose area is of another file. Of the titles alike
so far, those whose frame could hold bars go first, as the compliance
check's record of its size (`resolution`) tells it: 16:9 or 4:3 (its width
over its height within 0.03 of either), 576 lines or fewer (SD,
anamorphic), or a size it doesn't tell; then those whose frame is cut to
its picture (as 1920x800, which seldom holds a bar); then the extras. Of
each, the newest packages first, by when the complete version completed:
a title just packaged is the nearest to having its original retired, and a
new title gets its fit soonest; then movies before episodes. No title is
measured again within a day of its last measurement. A title given back
unmeasured waits 15 minutes before it is handed out again, twice as long
after each release in a row, a day at most, and the titles after it go
meanwhile.

A run that had its whole lease (not cut short by the window's end, nor
given back before the lease's end because its worker stopped) and did not
finish in it counts a costly run (`costlyRuns`). After two in a row the
next run that has its whole lease is the last (`last`): if it does not
finish either, the analyzer reports the title too costly to measure, an
unknown (`sampling.doubt` `cost`) of what it read, which a deletion wave
takes as any unknown of the original, and which stands until its file or
the method changes. A measurement ends the count.

The backfill reads its settings on every claim, so an instance starts it,
slows it or moves its hours without a restart:

- `picture.backfill` (`off`): `on` hands titles out;
- `picture.backfill.window` (empty: any time): when, `HH:MM-HH:MM` in UTC
  (it may cross midnight); an installation can keep the measurements out of
  the hours its library is watched, `02:00-07:00` say; empty, the default,
  any time; one that is no window hands out nothing;
- `picture.backfill.inflight` (`1`): titles handed out and not reported at
  once;
- `picture.backfill.rate` (`240`): titles handed out an hour at most; `0`
  none;
- `picture.backfill.lease` (`6h`): how long a title handed out is its
  worker's. A claim's `deadline` is the window's end or the lease's,
  whichever comes first: the analyzer stops a measurement still running
  then and gives the title back. A title whose run never reported back
  counts as a failed one once its lease ends. Six hours hold the whole
  measurement of a 3-hour 4K remux with room to spare (the analyzer's
  README has what a measurement costs); a crashed run's claim holds its
  title, and with `inflight` 1 the backfill, that long.

A deletion wave keeps a title's original while `picture.NeedsOriginal`
says so: the title has no area of what it plays now that says the
picture's area (state `measured`), and none measured of that original
(`measuredOn` `original`, its `sourceId`) that says it can't tell (state
`unknown`). The same reads off `com_nalet_katalog_currentpictureareas` (its
`state`, `measuredon` and `sourceid`) and `GET /api/picture/items/{id}`
(`state`, `current`, `measuredOn`, `sourceId`).

Every claim, its lease and each failure are rows of the table, so the
backfill resumes where it was after a restart of either side, and one
instance hands out titles at a time (an advisory lock). A title whose
file can't be found counts as a failure, and the next one goes.
`pictureAreas` (GraphQL, admins) says how far it is: the titles to measure,
those with an area of what they play now (`letterboxed`, `full`,
`unknown`), those still to measure, failed and handed out now, those
handed out in the last hour, the CPU the measurements took an hour of
video as the analyzer reported it, the settings as read and why it hands
out nothing now. An item's `pictureArea` is its area with `current`.

## Chapters

A title's chapters live in the catalog (`com_nalet_katalog_itemchapters`),
not in its package, which carries none: they are read from its original,
and a deletion wave keeps an original until its chapters are in the
catalog. Two readers read them. The analyzer reads the original's header
(ffprobe's chapters, nothing decoded), in its pass of a new title and in
the backfill below. The catalog reads the original's source record
(`sources/<id>/ffprobe.json` beside its `source.json`: ffprobe's whole
probe of the file as the library recorded it, its chapters among it, a
small JSON file that stays when the original is retired), and takes it only
when it is the probe its `source.json` names (`probe.sha256`, of its bytes)
and of the original the catalog holds (`file.sizeBytes`, the probe's
`format.size` where it gives one, and the catalog's size of the original):
any other record can't say. The catalog keeps each title's last read
(migration 055): of which original, by which reader, what it found, which
original the chapters in the catalog were read of (`rowsSourceId`; none for
chapters of no original known: written before the reads were kept, by a PUT
without a read, after a `DELETE`, or by the chapters database), and the
chapters a read replaced last (`replaced`), in the transaction that writes
the chapters.

**A title given another file** (`replaceSource`): the version made of the
new file carries none of the catalog's chapters while they are of another
original — read of the old one, or of none known while the title has had
another —, and the packager takes the chapters its new file holds, as it
does for a title the catalog has none of. Once that version is taken, the
catalog takes the chapters of the new original's source record, written in
the run that made it, as a read of the record settles a title: the old
original's replaced, kept to undo. A record that can't say leaves the title
to the backfill, which finds it missing its chapters (its current original
is the new one). The detected ranges (intros, credits) are the old file's
until they are detected again.

The analyzer's side, for the service account and admins:

- `PUT /api/chapters/items/{id}` `{"chapters": [{"startMs", "endMs",
  "title", "ordinal"}]}` replaces the title's chapters (0 <= start < end; a
  blank title is none, a NUL or another control character is dropped, a
  title longer than 120 characters is cut; an ordinal left out is the
  chapter's place in the list). With `"read": {"path", "sourceId",
  "fileSize", "found", "error", "transient", "note", "probe", "seconds"}`,
  what the read of the header was, and the `token` of the backfill's claim
  it read for, the catalog keeps the read and answers it (below). A PUT
  without `read` writes the chapters as it always did, of no original known:
  they settle nothing, and a `DELETE` leaves the title none of any.
  `{"released": true, "token"}` gives a title the backfill handed out back
  unread; it waits 15 minutes. 400 for
  chapters or a read that can't be taken (a failed read with chapters, a
  read with neither, a series), 404 for no such item. A catalog without
  migration 055 writes the chapters a read found and keeps no read; a read
  that failed or found none answers 503 there, and changes nothing.
- `GET /api/chapters/items/{id}` answers the title's `chapters`, its last
  `read` (`state`, `readFrom`, `confirmed`, `sourceId`, `rowsSourceId`,
  `replaced` (`{"at", "by", "sourceId", "chapters"}`), `path`, `fileSize`,
  `found`, `written`, `probe`, `seconds`, `reason`, `readAt`,
  `recordSourceId`, `recordAt`, `recordNote`, `attempts`, `failures`,
  `transients`, `nextAttemptAt`, `claimedAt`, `acceptedAt`, `acceptedBy`;
  null when it has none) and `missing`.
- `POST /api/chapters/claim` `{"worker", "limit"}` hands the backfill the
  titles to read: `{"items": [{"id", "type", "path", "sourceId",
  "durationMs", "token"}], "deadline", "settled"}`, or none, `"idle"`
  (why), `"settled"` (titles the claim settled from their records) and
  `"retryAfterSeconds"`.

The GET and the claim answer 503 without migration 055.

What a read is of is the original its claim named (`read.sourceId`, while
it is one of the item's), else the original of its file: in a folder of one
of the item's versions, the first original that version was made of; else
the source of the item's primary asset of that path. A read leaves its
title in one of these states:

- `read`: chapters found and written. A read's chapters replace the
  chapters of another original, and those of no original known when they
  are as many or more; the chapters they replace are kept on the read
  (`replaced`: when, by which reader, of which original, and they), and an
  admin's `revertChapterReplacement` (GraphQL) puts them back as the
  title's, keeping the read's to undo in turn. Chapters in the catalog that
  are the read's (as many, each starting within a millisecond, of the same
  title) are kept as they are, now of that original. Fewer than those of no
  original known, or than an earlier read of the same original wrote, hold
  the title (`held`).
- `none`: the original holds no chapter with a length (`found` the marks it
  held). A read of the header that finds none leaves the chapters read
  before of the same original as they are, and a none of it confirmed
  before; otherwise it is held against the original's source record: where
  the record holds chapters they are taken as a read's, read from it
  (`readFrom` `record`); where the record holds none with a length, or the
  compliance check's record of that original says it holds no chapter at
  all, the none is `confirmed`, and the chapters of another original (one
  the title had before its file was replaced) go with it, kept to undo;
  where the record can't say (no probe written, no chapters list in it)
  and the compliance check's says the original has chapters, the read
  counts as a failure; where nothing can say, or the storage did not give
  the record (an error of the storage, no answer within 5 s), the none
  stays unconfirmed, counts no failure, takes no chapter away and settles
  nothing, and the record is read again a day later. A none never deletes
  chapters of no original known: it holds the title. ffprobe cannot tell a
  file cut short before its chapters from one without them: only the record
  can.
- `held`: what a read found and the chapters in the catalog disagree (fewer
  chapters, or none, than those of no original known; fewer than an earlier
  read of the same original wrote), or the record's marks lie past the
  file's end and do not fit it an hour earlier. Its chapters stay as they
  are (a read that fails leaves it held), it is neither handed out nor its
  record read again, and its original is kept until an admin's
  `acceptChapterReads(items, take)` decides:
  `CATALOG` takes the chapters in the catalog as the title's, now of its
  current original (none, when it has none); `RECORD` its source record's,
  which replace the catalog's (kept to undo), or none, where its marks have
  no place in the file. A read of another original holds nothing of the
  current one.
- `failed`: the last read failed (`reason`), and the title's chapters stay
  as they are. A failure of the storage or of the worker (`transient`: no
  file to read, no answer in time, an error of the storage, a lease that
  ended, an original not on disk when its title came up) counts for
  nothing (`transients`) but its backoff (an hour, doubled each time, a day
  at most). A header read that ran on the file and could not read its
  chapters counts a failure (`failures`), once a backoff: one reported
  before the last one's backoff ended (the step's quick retries of a pass)
  only says why.
- `unreadable`: the fifth counted failure in a row, at least 15 hours after
  the first. It is handed out no more, and settles nothing by itself: an
  admin's `acceptChapterReads` (GraphQL, `take` `CATALOG`) accepts it
  (`acceptedAt`, `acceptedBy`), and then its original may go without its
  chapters.
- `pending`: handed out, nothing reported yet.

A report ends the claim its `token` names and no other: the analyzer's
pass reports without one and leaves a claim as it is. A report of a claim
handed out before another read was reported (a late one) changes nothing
but its claim: a late read never replaces a newer one, empty or not. One
whose token names a claim that ended already (its report came, or its
lease ended twice) changes nothing at all. Every read but a failure sets
when the title may be handed out again, a day later.

A title misses its chapters (`com_nalet_katalog_chaptersmissing`, a row a
title: `item_id`, `sourceid`, and its read's `state`, `failures`,
`nextattemptat`, `reason`, `readat`; `chapters.NeedsOriginal`, the GET's
`missing`) while it is a movie or an episode with an original present on
disk and no read of its current original settled it. Its current original
is its primary asset's source while that is present, else its newest
present one. While no read holds the current original for an admin, the
title is settled when the chapters in the catalog were read of the current
original (`rowssourceid`), when a read of it is a confirmed none and the
catalog holds no chapter, or is an unreadable an admin accepted; and by the
compliance check's record of the current original when it says the file
holds no chapter at all and the catalog holds none (a boolean
`srcEssence.chapters` false in a record whose key names that original). A
record that is missing, unread, no boolean or of another original settles
nothing: the view fails closed. Chapters of no original known, or read of
another original (one a title had before its file was replaced), count for
nothing until a read of the current original settles them, which the
backfill's record step does without rewriting chapters that are the
record's.

A deletion wave keeps the original of a title in the view. It tells a read
that found none from a title not read yet by the view itself, or by the
read: `com_nalet_katalog_chapterreads.state` `none` with `confirmed`, of
`sourceid` the current original, is a read that found none; no row,
`pending`, `failed`, an unconfirmed `none`, an `unreadable` not accepted,
a `held` one, or a read of another original, is a title not read yet.
Chapters written before migration 055 are of no original known, so every
such title misses them until the record step has read its record (at most
`chapters.backfill.records` an hour): a deletion wave reads the view only
once the backfill, switched on, has run over them.

The backfill reads the titles in the view. Each claim first has the
catalog read the source records of titles whose current original's record
it has not read yet (`recordSourceId`), at most
`chapters.backfill.records` an hour, 50 a claim, ten seconds at most. It
reads a record's chapters as the analyzer reads a header (the marks in
their order, a mark without a length left out); marks that all lie past the
file's end, as a broadcast's from 01:00:00 do, are read an hour earlier
when every one of them fits the file so, in order, and otherwise hold the
title: they are never taken for a file without chapters, as a single mark
of no length at its start is. A record that says takes the title's
chapters as a read does (above): its chapters settle it (those in the
catalog kept as they are when they are the record's), one that holds no
chapter with a length settles it as a confirmed none, the chapters of
another original going with it; chapters of no original known it never
deletes, nor replaces with fewer: it holds the title. One that can't say (no
probe written, no chapters list in it, not the probe its `source.json`
names, of another file, an error of the storage) is noted (`recordNote`),
and only then is the title handed out to the analyzer. Titles whose
version is complete go first (their originals are the deletion waves'
next), movies before episodes, none of a disc image, nor an episode
another's file covers, nor an unreadable or a held one. A title whose
original was retired with no chapters in the catalog has them restored
from its last original's record, after those (unless the compliance
check's record of it says it holds none; a record whose marks do not fit
the file holds no retired original, there being none to keep).
A claim answers within 20 s whatever the storage does. Each file it reads
(a record's `ffprobe.json` and `source.json`, the look for an original
before it is handed out) is read in a goroutine of its own and waited for
5 s at most; a read is started only when its wait ends within the claim's
time (the records' ten seconds, the claim's 20). One not answered in time
is left to finish on its own, and the claim reads no other file: its title
waits its backoff (an hour, doubled each time, as for any failure of the
storage) and counts no failure, and the claim answers with what it has
(`"idle"`: the storage did not answer in time; asked again in a minute).
At most two reads not answered are left behind in the process at once:
while both are, a claim reads no file at all and answers at once, its
titles as they were. A report's record (above) and an admin's
`take: RECORD` read their record so too.

The settings are read on every claim, so an instance starts it, slows it
or moves its hours without a restart:

- `chapters.backfill` (`off`): `on` reads titles;
- `chapters.backfill.window` (empty: any time): when, `HH:MM-HH:MM` in UTC
  (it may cross midnight), no record read either outside it; an
  installation can keep the reads out of the hours its library is watched,
  `02:00-07:00` say; empty, the default, any time; one that is no window
  reads nothing;
- `chapters.backfill.records` (`3600`): source records the catalog reads an
  hour at most; `0` none, and every title goes to the analyzer;
- `chapters.backfill.inflight` (`1`): titles handed out and not reported at
  once;
- `chapters.backfill.rate` (`120`): titles handed out an hour at most, each
  claim counted (`com_nalet_katalog_chapterclaims`, whose rows older than
  two days go); `0` none;
- `chapters.backfill.lease` (`30m`): how long a title handed out is its
  worker's. A claim's `deadline` is the window's end or the lease's,
  whichever comes first: the analyzer starts no read past it and gives the
  title back.

Every claim, its lease and each failure are rows of the tables, so the
backfill resumes where it was after a restart of either side, and one
instance hands out titles at a time (an advisory lock). `chapterReads`
(GraphQL, admins) says how far it is: the titles that miss their chapters
(`missing`, `missingPackaged`), the reads by what they found (`read`,
`fromRecord`, `none`, `unconfirmed`, `unreadable`, `accepted`, `failed`,
`held`), the titles whose chapters a read replaced (`replaced`), those
handed out now and in the last hour, the records read in the last hour,
when the last read was reported, the settings as read and why it reads
nothing now.

## Closed captions

Closed captions (EIA/CEA-608/708) ride in the video stream itself, an A53
cc_data SEI with each picture: no container says they are there, the
decoder's side data does, and a source record's `closedCaptions` comes from
a probe that decodes no frame, so its false says nothing. An original that
carries closed captions, or whose captions are not known, is not retired
(see [The library](#the-library)): a few windows of a package can show that
it has captions, never that it has all of them, so the deletion gate asks
the original alone. The catalog's captions backfill has the analyzer read
each original on disk (present or superseded) while its captions are not
read, in windows across its picture (the window plan, below), up to 48
video packets each from a keyframe, with ffprobe 7.1;
katalog-manager reads no media, it hands out where an original lies (a
stat) and keeps the reads (`com_nalet_katalog_sourcecaptions`, migration
058). It hands out an original only once its source record is written
(`recordedat`) and can be read (one that can't - not there, no JSON, a key
given twice, no essence object - is not handed out: a failure, after its
backoff, never a finding), and notes the size and quick hash the catalog's row has of
it then (`claimsize`, `claimqh1`: the row's `sizebytes` and `qh1`, not a stat
of the file), the length its record says (`claimdurationms`), the span of
its picture its records give (`claimspanstart`, `claimspanend`) and when its
record was written (`claimrecordedat`): a read is of that file, held to that
record. What was read in full of
the file at the original's place is not handed out again; once another file
is there (another size or quick hash: the scanner's Refix of a source not
recorded yet, or an adoption that upserts it, forget the read), it is.

The analyzer asks with `POST /api/captions/claim` (the workers' service
account and admins), `{"worker": "<its name>", "limit": n}`, and is handed
at most what the pace allows:

```json
{"items": [{"sourceId": "…", "itemId": "…", "path": "/…/film.mkv", "packets": 48, "token": "…",
            "durationMs": 600000}],
 "deadline": "2026-11-16T23:10:00Z"}
```

`durationMs` is the length the original's source record says
(`container.durationMs`; none where it says none), which the analyzer holds
the length it reads to, and the catalog holds its read to as well.

The window plan is one, for every place that reads or checks a read's
windows: a window at the picture's start, and one at 10, 30, 50, 70 and 90 %
of the picture's own presentation span (`start + at × (end − start)`), each
at most 30 s short of its end and never before its start - six windows,
every one of which a read has before it says "none"; a window says its own
fraction (one the tail short of the end says 0.9) and starts where it lies.
A picture two of whose places lie closer than a window reaches (48 packets
at its frame step, the read's `gop` and half a second: at 24 frames a
second and a `gop` of 0, one shorter than about 108 s) is read whole instead:
every packet decoded, one window at its start that says `whole: true`, how
many packets it counted (`packets`) and its leading pictures (`leading`: the
packets before its first keyframe in decode order and the first gop's
packets timed before it, 0 to 16). A read whole stands for the six windows,
and says "none" only where it is complete - it says its `leading` and
decoded every packet but them, or them too (`packets` − `leading` ≤
`frames` ≤ `packets`; one that says no `leading` is not complete; its
`packets` at the frame step reach the picture's span, within a frame step
and half a second), and its first and
last frames lie within a frame step and half a second of the picture's span
- and none of its frames shows captions; a longer picture read whole is
taken too, the stronger proof. A short picture read in windows, a whole read
among other windows or not at the start, and one that is not complete say
nothing of it. A window decodes 48 packets and is one of at least 24
frames. Every read says the span it read (`span`: `{"start", "end"}`,
seconds of the picture's clock: its first frame and the end of its last
video packet): one that says none, or one either end of which lies off the
span its records give by more than a frame step (one over the stored
probe's picture's `avg_frame_rate`, or its `r_frame_rate` where that is
exactly `0/0`) and half a second, says nothing of the picture; a `span` of another shape is refused (400). Every read says, too, the
longest run between two keyframes among its picture's first packets it
listed (`gop`, seconds, 0 or more; 0 or none said: fewer than two
keyframes), by which its windows lie at their places; one below 0 is
refused (400), and one longer than its first 1200 packets last at the frame
step says nothing of the picture, a read of the whole picture's too (one
exactly that long is taken). A number that is not finite (NaN, an
infinity), or a whole number too large for a float (10^400), in a span, a
gop, a count or a probe's value, counts as not stated, never a crash: the
PUT refuses a report that gives one (400), and a record or a stored probe
that gives a number written past a float (`1e999`, as the schemas' loaders
refuse it like Infinity) or a whole number of more digits than Python reads
(4300) can't be read. The span is the picture's own: a
picture that starts late, or ends before its file does, is read where it is.
The catalog takes it from the records as the record logic's `plan_of`
(schemas, `libv2_records.py`) does, without opening the file, but for a
Matroska picture whose own tag ends it before its sound: its span here ends
with the file still, so a read of it stays unknown and the original is kept
([The contract's deletion check](#the-library)). The picture is
the stored probe's one video stream that is no cover by the closed lists'
rule (below), wherever a cover lies - where none is, or two could each be
it, there is no plan; the start its `start_time`, else the probe's format's;
the length its `duration` (above 0), else the record's
`container.durationMs`, and the format's `duration` only where the record
gives none; the end the start plus the
length; the frame step one over its `avg_frame_rate`, or its
`r_frame_rate` where `avg_frame_rate` is exactly `0/0` (`num/den` of digits
alone - no space, sign or point -, both above 0, of no more digits than
Python reads, divided as Python divides; an `avg_frame_rate` missing or of
no such ratio, and a rate it states below one frame a second, the plan's
`minRate`, give none). An original of no stored probe, or
of one that gives no start, no length or no frame rate, has no plan, and is
kept ("its closed captions aren't known: its records give no plan of its
picture"); a read of it is kept as the finding `noPlan`, final for that file
and that record. The read's own length places nothing: it is held to
the record's (a window the tail short of the end, which a read places by the
length it reads, is the plan's window all the same where that length lies
within 2 s or 1 % of the record's). A record that says no length has no span, and the original
is kept ("its closed captions aren't known: its record says no length"); a
read of it is kept as the finding `noRecordLength`, final for that file and
that record. A read of five windows and none at the start (one made before
the plan was one) is not complete under the plan: it is not known until the
original is read again. A read that says its picture's captions can't be
told by windows (`captionsKnown: false`, its `reason` "hevc: needs the
packets' signature": an HEVC picture whose packets weren't read whole for a
caption signature) is kept as the finding `unscanned`, the hold of a picture
whose captions windows alone don't tell: no backoff, not handed out again
while its record is as it was. A [scan of every
packet](#the-scan-of-every-packet) that found none lets the hold go; and once
the record is written again with the picture's `captionSignature`, it is read
again, and the read lets it go. Any other `captionsKnown: false` is a failed read. The plan's numbers
are constants of the code (`internal/library/captions.go`); a test holds
them to the plan's values (the schemas' `library/v2/caption-windows.json`,
vendored in `internal/library/testdata` and pinned by its sha256, every key
of it known), and nothing reads a plan at run time.

With no item, `items` is empty and `idle` says why (`"captions.backfill is
off"`, …) and `retryAfterSeconds` when to ask again. It reports each with
`PUT /api/captions/sources/{sourceId}`:

```json
{"token": "…",
 "original": {"ffprobe": "7.1.5", "duration": 600.0, "span": {"start": 0.0, "end": 600.0}, "gop": 2.0,
   "sizeBytes": 7340032000, "captionStreams": 0, "offList": [], "captionWindows": [
   {"at": 0, "start": 0.0, "end": 1.88, "frames": 48, "captions": false,
    "interlacedFrames": 0, "repeatFrames": 0},
   {"at": 0.1, "start": 60.0, "end": 61.88, "frames": 48, "captions": true,
    "interlacedFrames": 0, "repeatFrames": 0, "keyframeBefore": true},
   {"at": 0.3, "start": null, "end": null, "frames": 0, "captions": null,
    "interlacedFrames": null, "repeatFrames": null, "keyframeBefore": null},
   …]}}
```

Each window is which of the plan's it is (`at`, its fraction of the span: 0
its start, 0.1 to 0.9; a window the tail short of the end says its fraction
and starts where it lies), the presentation seconds of the frames
it decoded (`start` to `end`; none of a window that failed), how many
(`frames`; 0, a window that failed) and whether one of them showed captions
(`captions`), and of the frames it decoded how many were coded as fields
(`interlacedFrames`) and how many repeat a field (`repeatFrames`), and,
where its packet listing showed no keyframe between the window's first
picture and its place, that it starts at the keyframe at or before its
place (`keyframeBefore: true`). A window that decoded frames says
`keyframeBefore` as `true` or `false`, or not at all (`false`): null or any
other value fails the window, and so does `true` of a read of the whole
picture.
`duration` is the video's length the read says (seconds), which its
record's is held to; where its windows lie, and which picture is read whole,
is the plan's, of the span the claim handed out. `sizeBytes` is the size of the file it read, as it found it (a read
says it; a read of no frame and a failure need not). `captionStreams` is
how many streams of closed captions of their own the read found (codec
`eia_608`, or tagged `c608` or `c708`: a QuickTime or MP4 track of them),
and `offList` what of the file it found off the closed lists, by the
analyzer's names (`container:<format_name>`, `stream:<codec_type>:<codec,
else tag, else none>`, `video-streams:<n>`, `codec:<codec_name>`,
`picture:vbi-lines`; see [The library](#the-library)). A file it could not
read is `{"error": "<why>", "ffprobe": "…"}`, with `sizeBytes` where it
found the file and `captionStreams` and `offList` where it listed its
streams (a file off the closed lists is not read further: `"error": "off
the closed lists: codec:vc1"`), and a claim given back unread `{"token":
"…", "released": true}`. A report's `package` part, of an older analyzer,
is taken no notice of.

A report names its claim (`token`): the one the original is handed out
under, which it ends, or the one whose lease ended last; any other is
refused (409) and changes nothing. Every report but a release names its
ffprobe (`ffprobe`, as `ffprobe -version` names it: `7.1.5`, `n7.1.1`,
`7.1.1-static`, `n7.1.5-12-g…`, or its first line, `ffprobe version 7.1.1
…`): 7.1, the release the reads were tested with, alone, until another is.
One without it, one of another release (`9.0.2`, which says no stream's
`closed_captions`), one that names no release (a build of the development
branch, `N-…`), a read without windows, a report that gives one of its
own keys twice (in any case: `Token` is `token`), a window that carries the
catalog's own `unreadable` (a window it kept as failed has it; a read
doesn't say it) and a report of no read are refused (400) and change
nothing, as is a read that says no `sizeBytes`. A window that is no window
(`at` outside 0 to 1, `end` before `start`, captions in a window of no
frame, a value of another type, a key given twice, in any case) is no 400:
it is kept as a failed window and said, and what it found where it decoded
frames, or where how many it decoded can't be read, stays (below). A read none of whose windows decoded a frame is kept as a failed
one: it can't say there are none. So is a read the catalog can't take as
one of the video: its windows not in the order of the video, none said for
a planned place (the start among them), a window that lies off its place
(the plan's, of the span the claim handed out: its first frame within the
greater of 10 s and the read's `gop` and 0.5 s of it, before or after; a
window at the keyframe at or before its place, `keyframeBefore`, up to 30 s
before it, as a long group of pictures puts it; of a `gop` of 0, or none
said, only at its own place, within a frame step and half a second: a
window is in place by where it starts, not by its distance), one that
decoded fewer than 24 frames, no
length said; and a read of a file of
another size than the one handed out (another file, or one still being
copied). Each is handed out again after its backoff. A read of the file
handed out of another length than its record's (`durationMs`, by more than
2 s or 1 % of it, the more), and one of an original whose record said no
length, or whose records gave no plan of its picture, is a finding about
the record or the file, of its own (`finding` `lengthMismatch`,
`noRecordLength`, `noPlan`): the original is kept for good on it,
with the standing of captions not known ("its closed captions aren't known:
its length is not its record's: a read of its original says it lasts 610 s,
and its record 600 s (within 6 s)"), and it is not handed out again - for
that file and that record: once the file is another (its size or quick
hash) or the record is (written again), it is to read again, once. A
failure that found what keeps the original anyway, of the file handed out
(its `sizeBytes` the claim's) - something off the closed lists, or a stream
of captions of its own - is kept as found: no read again of the same file
changes it, so it is not handed out again, counts as read, and the gate
keeps the original on it (not known for good, or carried). One with a window
that decoded none is kept, that window said (`reason`), and handed out again
after its backoff. Any report that leaves the original not read in full - a
window that decoded no frame, windows that say nothing of interlaced or
repeated frames, a read refused, a failure - counts as a failure and waits
its backoff, so no original is handed out again a second later. The answer is what the
catalog keeps now: `{"sourceId", "itemId", "original": {"state",
"captionWindows", "captions", "ffprobe", "framesDecoded", "duration",
"reason", "readAt"}, "attempts", "failures", "nextAttemptAt",
"claimedAt"}`; 404 for no such original, 503 without migration 058. A read
keeps what it found and lets go of a retirement of that original the retire
job held for want of it. The worst a read says decides: a window of the
file handed out that decoded frames and showed captions, or counted frames
coded as fields or repeating a field, is kept as found, whatever else of
the read failed or was refused (a window far from its place, a malformed
count, a key given twice: captions true in any value of it), from a claim
whose lease ended too; once kept, no later read of the same file replaces
it, and it is not handed out again. Otherwise a late report of a claim whose
lease ended replaces no read made since. A read that found nothing is of
its record as it was: once the record is written again (`recordedat`: a
record that carries a caption signature, a length), the original is read
again, and the read lets go of the hold. It does so in the same
transaction and under the title's lock, which the retire job takes to write
a hold too, so that a hold written while a read lands sees it; a failure
keeps why, leaves a read as it is, and waits a backoff (an hour, twice as
long after each failure in a row, a week at most).

The originals whose retirement waits on their captions alone go first: the
retire job notes them when it holds one (`retirewaitingsince`, migration
059) - its title has a complete version, and nothing else keeps it, neither
the deletion gate's other rules nor its chapters and picture area, and what
keeps it is what a read may tell (its captions or its frames' fields, not
the closing rule, a record that says no length or a picture whose captions
windows alone don't tell, which no read lets go of) - and
clears the note once anything else decides it, so the claim orders by the
note and reads no gate. Then those of titles with a complete version (the
deletion's next), then the rest; the oldest first in each. So the deletion
waves go on as soon as the originals they wait on are read, not once the
whole library is. The backfill is on by default: the deletion gate's
captions rule ships with it, so that the deletion waves go on. The settings
are read on every claim, so an instance stops it, slows it, speeds it up or
moves its hours without a restart:

- `captions.backfill` (`on`): `off` stops it, and then every original whose
  captions are not read yet stays kept, the safe side;
- `captions.backfill.window` (empty: any time): when, `HH:MM-HH:MM` in UTC
  (it may cross midnight); an installation can keep the reads out of the
  hours its library is watched, `02:00-07:00` say; empty, the default, any
  time; one that is no window hands out nothing;
- `captions.backfill.inflight` (`2`): originals handed out and not reported
  at once;
- `captions.backfill.rate` (`600`): hand-outs an hour at most, an original
  handed out again counting again (`com_nalet_katalog_captionhandouts`
  keeps the hour's); `0` none;
- `captions.backfill.lease` (`10m`): how long an original handed out is its
  worker's. A claim's `deadline` is the window's end or the lease's,
  whichever comes first. An original whose run never reported back counts a
  failure once its lease ends, one not on disk when it comes up too; one
  given back waits 15 minutes.

The first pass over a library takes as long as the rate and the in-flight
limit allow: raising both (`captions.backfill.rate`,
`captions.backfill.inflight`) shortens it roughly in proportion, at the
cost of the reads the storage serves at once; whoever knows the storage
decides.

Every claim, its lease and each failure are rows of the table, so the
backfill resumes where it was after a restart of either side, and one
instance hands out originals at a time (an advisory lock). `captionReads`
(GraphQL, admins) says how far it is: the originals on disk, those read in
full of the file at their place (`withCaptions` of them with captions),
those a read found of another length than their record's (`lengthMismatch`,
their source ids `lengthMismatches`: a finding about the record or the
file, none of read nor of to read), those a read found their record
leaves not known (`awaitingRecord`: it says no length, or its records give
no plan of its picture; kept until the record is written
again, which has them read again, none of read nor of to read) and to read
(`toRead`, those read with a window that decoded no frame, one that says
nothing of interlaced or repeated frames, a read refused or of another
file among them; a read that found captions counts as read), the failed
ones,
those handed out now and the hand-outs of the last hour, when the last read
was reported,
the settings as read and why it hands out nothing now. Its `packaged`,
`packagesRead` and `packagesWithCaptions` are 0: no package is read.

### The scan of every packet

Windows are samples: they can show that an original has captions, never that
it has none. The contract's deletion check lets an original go only where a
scan of every packet of its picture found none
([The contract's deletion check](#the-library)). The analyzer makes that scan
where a claim asks for it, and it reads the whole file, so an installation
switches it on:

- `captions.scan` (`off`): `on` has the backfill ask for scans. Off, nothing
  is read that was not read before, and an original without a scan stays kept;
- `captions.scan.perday` (`24`): scans handed out in 24 hours at most; `0`
  none.

`captions.backfill` and `captions.backfill.window` hold for scans too. One scan
runs at a time in the whole installation. A scan is asked for of an original
on disk

- whose title has a complete version;
- whose windows were read in full and show neither captions nor fields;
- of an HEVC picture too, whose windows tell nothing: the deletion check takes
  what a scan of it found (`library.ScanTellsUnscanned`, the one place to
  switch that);
- that has no complete scan of its file (size and quick hash) and its record
  (`recordedat`). One in an older form than the deletion check reads (5) counts
  as none to the check, and it is made again only once a deletion of the
  original was looked at and waits for its captions: held for them, noted as
  waiting for them alone, or left out of a retire list for them. One that found
  captions stands in any form: the original is kept;
- that fits in what is left of the window: 10 minutes at least, and three reads
  of its file at 50 MB/s.

Reads go first: a scan is handed out only where no original waits for its
windows to be read. A scan takes one place of `captions.backfill.inflight`, and
one place is always left to the reads. Those a window's end cut go first, then
those the retire job holds for their captions, then the oldest. An original
that is not at its place, whose records can't be read, or whose storage went
away during its scan comes after all of them, the one looked at longest ago
first. Where a claim looked at originals (8 at most) and none can be scanned,
the analyzer asks again after a minute, as it does for the reads.

An analyzer that can make a scan says so in its claim, `{"worker": "…",
"limit": 1, "scan": true}`; one that says nothing is handed out reads alone, as
before. The job of a scan is alone in its claim and says `"scan": true`; its
`deadline` is the window's end, none where no window is set. While it scans,
the analyzer says so every minute, `PUT /api/captions/sources/{sourceId}`
`{"token": "…", "scanning": true}`, which begins the claim's lease again (5
minutes at least): 409 where the claim is no longer its own, 410 where scans
were switched off; either ends the scan. One whose lease ended is taken up
again, its failure taken back, while the original was not handed out again and
no other scan runs.

The report is a read's, its `original` with the `scan`, and beside it `scanOf`
(what it was made of), `qh1` and `scanLogic`, or `scanError`. The scan is held
to the stored probe, to the size, the quick hash and the sha256 of the record,
and to the plan's form, by the deletion check's own functions, and it is kept
as sent, key for key, in the read's report (`readreport`), where the deletion
check reads it. How it ends:

| report | kept as | next |
| --- | --- | --- |
| complete, no captions, of the file its record names | `none` | none |
| captions, however far it came | the read's captions, `captions` | none: the original is kept |
| complete, and it tells nothing (packets fewer than the container counts, not to the file's end, a sha256 that is not the record's, …) | `untold` and why | none, until the file or its record is another |
| `scanError`, not complete, no `scan`, of another file, windows not read in full | `failed` and why; the read before it stays | after 1 h, then 2 h; none after the third |
| a scan of another form (an analyzer older or newer than the check), or one that says more than the check knows (it reads as a scan without those keys) | `form` and the keys, no failure | no scan is asked for of any original for 24 h, or until the catalog's check is of another record logic: then again at once, one at a time and within the day's pace |
| after its lease ended | nothing (408); captions are kept | sent again for the original's next claim |
| given back, `reason` `deadline`, `seconds` above 0 | the seconds | in another window with more than that left; none after the third |
| given back, `reason` `away` (its storage ended it) | one of the day's scans, no failure | after 15 minutes, after the others |
| given back, `stopping` | one of the day's scans, no failure | after 15 minutes |
| given back, `deadline` not started | nothing | after 15 minutes |
| nothing within the lease | `failed` | as a failure |

An original whose records already say that no scan could tell (no plan, no size
or quick hash, a codec no scan reads, a count of pictures that can't be read)
is `untold` without its file being read; one not at its place, or whose records
can't be read, waits an hour, and that is no failure.

`captionReads` says how the scans stand: those that wait (`awaitingScan`), those
scanned (`scanned`), those whose scan tells nothing (`scansInconclusive`), those
no scan is asked for any more (`scansFailed`; the admin's mutation
`retryCaptionScans` has them wait again), those no scan is asked for as the
deletion check keeps them whatever one finds (`scansHeld`: 0 while it takes the
scans of HEVC pictures), the reasons
with how many originals each holds (`scanProblems`), the scans that run
(`scanning`: whose analyzer said so within the lease) and were handed out in 24
hours (`scansLastDay`), the settings (`scan`, `maxScansPerDay`), when an
analyzer that can make a scan last asked (`scannerSeenAt`), and why none is
handed out now (`scanIdle`: the setting off, outside the window, no such
analyzer within 2 hours, originals that wait for their windows to be read, …).

A scan that found no captions does not let every original go: the check holds the
package to what the same scan counted, where each sound starts and how many
lines each subtitle has ([The contract's deletion check](#the-library)).

## Scanning

A scan is of one library ([Libraries](#libraries)): it walks its folders, a first library's
default folder among them, the scan root (`SCANNER_NFS_ROOT`, default
`/var/lib/katalog/media`; with the library's v2 layout, `ARRIVALS_ROOT`), where it takes the
files of its kind. `scanLibrary` and `scanLibraries` start one, `triggerScan` one of every
library (below), and so does a folder a library is given. It takes in
video files (`.mkv`, `.mp4`, `.avi`, `.mov`, `.m4v`, `.webm`) and the subtitle files beside
them (`.srt`, `.vtt`, `.ass`, `.ssa`). Audio files (`.flac`, `.mp3`, `.ogg`,
`.m4a`, `.opus`, `.wav`) become items of type `track`, which nothing plays yet.

- In the default folder, a file under a `series/`, `tv/`, `shows/` or `tvshows/` folder, or
  whose name numbers an episode (`S01E02`), is an episode; any other video is a movie. In a
  folder added to a library the library's kind says it ([Libraries](#libraries)).
- The title is the file name with dots and underscores as spaces and the year taken out; the
  year is the one in brackets, else the first from 1900 to 2099.
- An item is keyed on its file's absolute path, so a later scan finds the same item. A file of
  the size and the time the catalog has of it writes nothing. One that changed has both
  recorded in its asset; its title is not marked changed, and is not processed again.
- **One scan of a library runs at a time**, whichever instance of the service runs it: one
  asked for meanwhile is answered with it (and follows one of reported files alone, see [As
  files arrive](#as-files-arrive)), and one of another library waits for none. A
  library given a folder while it is scanned is scanned again after.
- **A new file that is still being written** is no title yet: one that changed less than
  `scan.settle` ago (a setting; default `60s`, `0` to `1h`) is looked at once more at the end
  of the scan, which waits for it 2 minutes at most, and passed over when it did not settle
  (`still-changing`). The next scan takes it in.
- **A scan removes no title.** One whose file a scan did not find is marked
  (`PlaybackAsset.missingSince`, `items(missing: true)`, `Library.missing`), and loses the mark
  once a scan finds the file again. It is marked only when the file is not there, on two
  looks, and its folder is: nothing in a folder that is not there, can't be read, holds no
  file (hidden ones aside) as one no disk is mounted at, or went away during the scan is gone,
  also in a library's folder inside the default folder. Such a folder is
  listed as `folder-unavailable`; so is a title's own folder that is left without a file, whose
  title is not marked. While a volume of the library's folders is not mounted, a file that may
  have been on it is left as it is too; with the volume's root as the folder that is any
  title in a folder of its own that went. An extra's file is asked the same way. A disk mounted
  below a library's folder that takes its folder with it can't be told from a folder someone
  deleted: its titles are marked until it is back. A title whose file lies in another library's
  folder is marked by neither library's scan. A title's file handed over again at its place
  (`POST /api/ingest`, `replaceSource`) loses the mark at once.
- **The files a scan lists** (`scanFiles`, and all of them as CSV from
  `GET /api/manage/scans/{id}/files.csv?show=&search=`, also at `/scans/{id}/files.csv`
  beside `/query`): each one it added, found changed (`changed`, `back`, `moved`), found
  gone or passed over, with why. They are written while it runs, every 5 seconds at least, up
  to 100,000 of a scan; `ScanJob.unlisted` counts the others. The CSV has the columns
  `file,what_happened,kind,reason,title,id`. 30,000 listed files take 13 MB of the database.
- Scans are kept for 90 days, and the last 20 of each library as long as it is there; the
  service deletes the others, with their files, a few thousand rows at a time.
- **`triggerScan`** starts a scan of every library and answers that of the first by name, a
  scan that runs, as it always did. While no library has the default folder it starts one more
  that makes the first libraries of what lies there, each scanned then; it answers that one when
  there is no library. The files that belong to no library, songs, go with the scan of the
  first movies library, else the first shows library's, else the one that makes them.

### Details beside the files

A scan reads a **details file** beside a title, the small XML file of the common sidecar
format, and gives the title what it says. The catalog writes, moves and deletes nothing.

| title | file |
|---|---|
| movie | `<video name>.nfo`, else `movie.nfo` where the folder holds no other title's video |
| show | `tvshow.nfo` in the folder that names the show |
| episode | `<video name>.nfo` |

- **Names** are matched whatever their letters' case. **A file** is XML of at most 1 MiB that
  starts with `<movie>`, `<tvshow>` or `<episodedetails>` (the type of its title); what
  follows that element is not read. No entity beyond XML's five is expanded, none is fetched.
  UTF-8 and UTF-16 are read, also a UTF-8 file whose first line says UTF-16.
- **Fields**: `title`, `year` (`<year>`, else the year of `<premiered>`, an episode's
  `<aired>`), `plot` as the description (its first 10,000 characters), `genre` (20 at most,
  replacing the title's), `originaltitle` and `rating` (`<rating>`, else the default rating of
  `<ratings>`, on a scale of 10; 0 is none). A value that breaks its rule is left out. The ids
  (`uniqueid` of `tmdb`, `imdb`, `tvdb`) become the title's ids (below). No age rating, cast,
  season or episode number, or picture address is read.
- **Ids settle the match.** A number of zeros alone and what is not a number are no ids; a
  number is taken without leading zeros. A scan writes no id of a movie or a series: its
  look-up does, once TMDB has answered (ids are marked `details` in the database). Enrichment
  asks TMDB which title of the kind has an `imdb` or `tvdb` id, takes a `tmdb` id by the
  title's kind, and never searches by name for such a title. An `imdb` or `tvdb` id counts
  for more than a `tmdb` id that disagrees; where one id of the file names the title's match,
  the match stays. An episode's ids are written by the scan, an episode's TMDB id under
  `tmdb-episode`.
- **A match gives way only to an answer.** Another id than the match's replaces it once TMDB
  has answered for it and for its title, and is put in place whole ([Identify](#identify)).
  Until then nothing of the old match goes, and a look-up without an answer (a 404 of the
  look-up by id included) leaves the step `failed`, which is retried. A match by an IMDb id
  alone that gets a TMDB id is looked up anew.
- **Where an id changes nothing**, the title's tmdb step says which id of which file: one
  TMDB knows nothing of on a title that has a match, an `imdb` or `tvdb` id of the other kind
  (a film's beside a show), and one another title of the same type has, which also names that
  title and is never given to a second one. A title without a match keeps the file's details
  where TMDB knows none of its ids: its step is `skipped`, its match “not matched”.
- **Whose ids are left out**: a title matched by hand, a locked title, and a movie or series
  whose match nothing says the maker of, as of every match from before migration 073: its TMDB
  id, or, without one, the IMDb or TheTVDB id of a title nobody has changed since. (A match
  from before it held by such an id alone, on a title changed since, takes a file's id.)
  Matches made since note their maker, a hand-over's too. To move such a title, match it by
  hand. A file that breaks or goes keeps the ids it gave. A hand-over's ids are kept out by a
  file's id of the same source alone.
- **Who wins**: a locked title and a field an admin set (title, sort title, year, tagline,
  description, rating, genres), then the file, then enrichment, then the file's name
  ([a title's fields](#a-titles-fields)). Enrichment, a refresh
  and a re-match leave an admin's field as it is. It stays the admin's until the title is locked
  and unlocked again, which gives it back and has the file read again.
- **A file's title chooses no match.** While a title holds a file's title or year, enrichment searches
  by what it is called apart from its files: before the first file wrote it, and of a series
  since its latest match. So a wrong file cannot give a title another one's age rating or
  data. `identify` sent the title a file gave, with or without the title's year, is taken as
  sent without one; an id, or other words, are used as typed.
- **A file makes no two shows one, and no show two.** A show's folder finds a series by the
  name the scanner made it under (`scantitle`), by its sort title unless a file wrote that
  one, and by the name it is called apart from its files (the reference database's since a
  match, else the one before the first file). A name that only a `tvshow.nfo` gave finds
  nothing, and where the year chooses among shows of a name, a file's year does not.
- **Reading**: a new title's file is read before enrichment is asked; a known title's when it
  came, changed (its size or time) or went. A title and a year that go are at once what they
  are apart from the files; what else the file no longer gives is enrichment's, which is
  asked. Genres it gives no more are replaced by the match's at the next refresh that reaches
  the reference database, also after a restart. A description or a rating that enrichment has
  nothing for keeps its value, and so do the genres of a title it did not match. A file that
  went while its title was locked is taken back at the first scan after the unlock.
- **A file that can't be read** is listed among the scan's files (`details-unreadable`) and
  keeps what it gave before; one that changed less than `scan.settle` ago is left to the next
  look. Plain text under a details file's name, or an empty file, is listed once for each change
  of it. A link is followed, as a video's is.
- **`scan.sidecars`** (a setting) turns it on and off. A new installation has it on; where the
  catalog held titles when migration 071 ran, it is `off` until an admin sets it to `on`. Off,
  no file is read, the fields keep their values, no file's id is followed, and enrichment may
  replace the values at its next refresh: a matched title's genres by the match's. Turned on
  for a catalog that has titles, the next scan reads every details file: the titles get their
  files' fields, and those whose files give ids are looked up by them, one at a time, a match
  giving way as [above](#details-beside-the-files).
- `Item.sidecarFiles` answers what was read of a title.

### A title's fields

`Item.fieldSources` says of each field of a title where its value comes from:

| source | the value |
|---|---|
| `MANUAL` | an admin set it, or emptied it |
| `FILES` | a file beside the title gives it |
| `ENRICHMENT` | the title's match, by TMDB or OMDb |
| `FILE_NAME` | the scanner's reading of the file's name, or nobody knows |

The fields are `title`, `sortTitle`, `originalTitle`, `year`, `tagline`, `description`,
`genres`, `tags` and `minAge`. An empty field has no source, unless an admin emptied it. Each
source gives way to those above it: a refresh leaves what an admin set or a file gives. Tags are
always an admin's. The minimum age is an admin's where `setMinAgeOverride` set one, else
enrichment's, of the title's certification.

- **`FILE_NAME` promises nothing.** It is also said of what a title was handed over or created
  with, and of a value an admin typed and gave back: any other source may replace it.
- **A title from before migration 076** has no source noted. Until its next refresh, scan or
  edit notes one, a field an admin holds is `MANUAL`; a value its details file gives is `FILES`;
  any other is `ENRICHMENT` where the title is matched and `FILE_NAME` where it is not. A text
  changed without a lock before migration 071, and a tagline changed without one since, left no
  mark: it reads as the match's, and a refresh replaces it, as before.
- **`metadataLocked`** makes the title, the sort title, the year, the tagline and the description
  `MANUAL`, and keeps the rating, the runtime and the credits as they are. `updateItem` marks the
  fields it changes, locked or not; unlocking gives back all but the tags
  and the minimum age.
- **`originalTitle`** is the title as the work was first released, where that is not the title
  itself: a details file's, else TMDB's. OMDb and episodes have none. With migration 076 an
  unlocked title gets the one its details file gives at once, a locked one once it is unlocked or
  the field is given back; a title whose files give none gets TMDB's at its next refresh.
  The title's record says it as `titles.original`.

`updateItemFields(id, set, giveBack)` writes the fields one by one, for admins, in one step or
not at all:

- **`set`** stores the fields it names, `MANUAL` from then on, and changes nothing else. `null`,
  `""` or `[]` empties a field by hand; the title can't be emptied. No refresh, new match, scan,
  details file or hand-over changes a field that is by hand, and genres by hand are not added to.
  A minimum age emptied leaves the certification's in force. A field given by a variable that was
  not sent is left out; an operation that uses such a variable elsewhere too is refused whole, with
  `VARIABLE_NOT_SENT`.
- **`giveBack`** gives fields to the next source, and the answer holds their new values: a details
  file's, unless `scan.sidecars` is off, else enrichment's, else, for the title, the sort title
  and the year, what the file's name says. Tags and a minimum age given back are none. A sort
  title that is not by hand goes with a title given back, and stays while the title is by hand.
  Of a locked title, a field given back follows its source again, a changed details file too,
  until the title is locked anew.
- **Enrichment** is asked before the answer, by the title's match, never by a search: a title
  without a match has nothing of it. A title matched to another meanwhile is asked for again.
- **Refused**, with nothing changed: `ENRICHMENT_UNAVAILABLE` (no key, or no answer),
  `ITEM_FIELD` (a value the field does not take, or a field both set and given back;
  `extensions.field` names it), `CATALOG_BUSY`, `NOT_FOUND`. `CATALOG_FAILED` is a failure of the
  catalog itself, whose log says why.

### Scans by themselves

The catalog starts a full scan of a library by itself as the library's `scanMode` says;
`Library.nextScan` is when.

| `scanMode` | Its scan starts | `trigger` |
|---|---|---|
| `schedule` | `scanInterval` minutes after its last full scan ended, whoever started that; at once when it was never scanned | `schedule` |
| `watch` | every night at `scan.nightly` (a setting, a time of day; default `03:00`) | `nightly` |
| `watch` | once after its watch began, and at intervals while it can't be watched ([As files arrive](#as-files-arrive)) | `startup`, `watch`, `schedule` |
| `manual` | never | |

- **The nightly hour is the server's local time**: of the zone `TZ` names, UTC without one.
  Every time a scan is counted from is the database's clock, and one ahead of it, from
  before a clock was set back, counts for nothing.
- **A missed night is caught up once**, when the service is up again, however many went by.
  None is caught up from before the library's scan mode, interval or folders or the setting
  were changed, nor when a full scan ended after the hour.
- **A scan that failed counts as one that ended**: the next is at its time, not at once.
- **An existing catalog is not scanned**: its first libraries have the mode `manual`, and
  nothing starts before they are made. One that has none, as it holds songs alone or was
  scanned and holds nothing, is not scanned either, nor is a library without a folder.
- **A new install**, one without a library, without a title of any kind and never scanned by
  a version before the libraries, scans the default folder itself, at its first start and
  every night, until a file there makes the first library, which is watched.
- **Once the last library is deleted** nothing is scanned at once: the default folder waits for
  the next night. When every deleted library had the mode `manual` it is not scanned at all, and
  the library that a scan someone asks for makes has `manual` too.
- **They run one after the other**, over every library and every instance, the one due longest
  first, so that a night's scans do not read the disks at once. A scan someone asks for waits
  for none of them.
- **One instance starts them**, the one that holds an advisory lock of the database. It holds
  it on a connection of its own, one more than the pool's (`idle_session_timeout` ends one that
  says nothing for 2 minutes; PostgreSQL before 14 has no such setting, and there the system's
  own timeout for a dead connection does), and starts scans over that connection alone: with it
  the lock is lost, nothing more is started, and another instance goes on within 15 seconds. The
  lock belongs to the database's session: the service reaches the database directly or through a
  pooler in **session** mode only. A lock that is lost all the same is noticed at the next look,
  every 15 seconds. A scan whose instance is gone is waited for until it is taken for lost, 15
  minutes after its last word.

### As files arrive

The instance that starts these scans watches the folders of each library with the mode `watch`
too, and of an install without a library the default folder (`internal/folderwatch`, inotify):

- **What is reported** is scanned once nothing was reported of it for `scan.settle`: a video, a
  song, a disc image, a subtitle file or a details file that came, changed or went, and a folder
  with what lies in it. All that is quiet then is one scan with the scope `changes` and the
  trigger `watch`, which looks at these paths alone. It marks a title whose file went by the
  full scan's rules, and waits while another scan of the library runs. Extras that went are
  left to the full scan.
- **A file that failed** there, as it could not be read or the database refused it, is tried
  again with the next scan of what is reported. It starts none itself, nor does a change of its
  rights alone: when nothing else arrives it waits for the night.
- **A scan someone asks for** while such a scan runs is answered with that one, and a full one
  by who asked follows once it has ended, one however many ask. Only the instance that was
  asked knows of it: when that stops before, the full one does not come, and is to be asked for
  again.
- **`Library.watching`** is `ON`, `UNAVAILABLE` with `watchingNote`, `OFF` by the scan mode, or
  null while it is not known yet or no instance watches. When an instance of the version before
  takes the lock over from one that watched, the libraries say `ON` although that one watches
  nothing, until one of this version has the lock again.
- **`UNAVAILABLE`** is a library with a folder whose storage does not report every change, for
  which the system has no watch left, or that is away. It is scanned in full at intervals: an
  hour after its last full scan ended, or ten times as long as that took when that is more (5
  minutes: after 1 hour, 30 minutes: 5 hours, 2 hours: 20 hours). The nightly scan stays, and
  is the only one after a longer scan, after one that failed and before the first. The library is
  watched again once it can be: a folder that is away is looked for every 15 seconds, the others
  every hour or when the library's folders change. Storage counts as reporting only when its
  file system is one of a list of a machine's own (ext4, XFS, Btrfs, ZFS, tmpfs, overlay and the
  like); a network share, a virtual machine's shared folder and a file system in user space are
  not on it. What another machine writes to a disk that this one has as its own can't be told.
- **A full scan follows whenever nothing was watching**: after the service started, after a
  folder or a mode changed, after another disk was mounted at a folder or below it, after the
  system lost reports (more than it keeps, or more than 10,000 paths at once), after a scan of
  what was reported failed. The folders are watched anew each time, as the report of a folder
  that came may be among the lost ones. The full scan rests 10 minutes after the last one ended,
  an hour after one that failed, so that a service that starts again and again does not read the
  disks each time.
- **After lost reports**, and a failed scan of what was reported counts as such, the folders are
  watched anew a minute later, and twice as long each time it happens again (2 minutes, 4, 8 and
  so on, at most as long as an `UNAVAILABLE` library rests between two full scans), as each new
  watch reads the name of every folder. An hour without a loss after that wait makes it a minute
  again. While it waits the library is `UNAVAILABLE`, and its note says that reports were lost.
- **A folder that can't be read** inside a library's folder, and one whose name begins with a
  dot, is not watched and keeps no other from it.
- **Limits**: one watch for each folder (`fs.inotify.max_user_watches`; 100,000 folders take 2
  seconds and 23 MB) and one watcher for each library (`fs.inotify.max_user_instances`).

## Ingest

`POST /api/ingest` (an admin, the service account, an addon) takes a file
on disk in as a title, as the scanner takes in one it finds: the item, the
file as its primary asset (with the v2 layout from the arrivals alone, with
its source), its scan done and its `discovered` event sent, so that the
pipeline runs. It knows nothing of how the file got there.

```json
{"path": "/var/lib/katalog/media/Big Buck Bunny (2008).mkv", "type": "movie",
 "title": "Big Buck Bunny", "year": 2008, "identity": {"tmdb": "10378", "imdb": "tt1254207"}}
```

- **`path`, `type` and `title`** are required; `year`, `description`,
  `sortTitle`, `sizeBytes` and `metadataLocked` (enrichment leaves the
  metadata given alone) go with the title. The size kept is the file's own where
  the catalog can read it, whatever `sizeBytes` says. A disc image is refused
  (see [Disc images](#disc-images)).
- **An episode names its series one way**, with its `seasonNumber` and
  `episodeNumber`: by its catalog id (`parentId`, a series or a season of
  one) or by its identity (`series`). One with neither, or with both, is
  refused (400): an episode with no series would play as an orphan. So is a
  `parentId`, of any title, that is no item of the catalog.
- **An identity** is an object of ids by reference database, one or more of
  `tmdb`, `tvdb` and `imdb`, each a string of its form (digits; `tt` and
  digits); any other key or form is refused (400). `series` is the series'
  of an episode, `identity` the title's own: a movie's, or an episode's,
  whose TMDB id is kept where the catalog keeps an episode's, under
  `tmdb-episode`.
- **`path`** is under the media or the packages root or in a folder added to a
  library; with the v2 layout under the arrivals alone. In a library's folder a
  title of the kind the library does not hold is refused (400), and `series`
  finds the series of that library alone, or has it made there.
- **Idempotent on the path:** the same file again is its title, `created:
  false`, and nothing happens; one a scan took first gets
  [the identity it is handed over with](#a-file-a-scan-took-first).
- **A file that goes meanwhile**, deleted with the title that had it by another
  path say, is made no title of (409); nor does the title of an original that
  moved follow it to a place where it is no more (409): its asset and its source
  name the old place still. A scan leaves such a file to the next one. An
  original that moved and that something else is changing, to retire it say, is
  answered 503 without an `itemId`: the same ingest is to be made again.

The answer is the catalog's ids. `seriesId` answers an episode handed over
by its series' identity, `covered` one whose body says where its file ends:

```json
{"itemId": "8c1cee73-…", "created": true, "seriesId": "f3ab0c45-…", "covered": ["43afc194-…"]}
```

### By identity

An addon holds no catalog ids: it hands a title over by the identity it has
outside any one library, and the catalog, its sole writer, finds or makes
the rows:

```json
{"path": "/var/lib/katalog/media/Example Show/Example Show - S04E07E08.mkv", "type": "episode",
 "title": "Example Show", "year": 2020, "series": {"tmdb": "97546", "tvdb": "371572"},
 "seasonNumber": 4, "episodeNumber": 7, "episodeEnd": 8}
```

- **The series** is found by its ids (`com_nalet_katalog_itemexternalids`):
  by the first of `tmdb`, `tvdb` and `imdb` the body names that finds a
  series, and of a show the library holds twice the series made first, the
  one katalog-api's holdings answer for. A series found keeps its ids as
  they are. When none holds any of them, the series is made as the scanner
  makes one it finds: the body's title and year, the title in lower case as
  its sort title and the name the scanner finds it by (`scantitle`), a row
  for each of its ids, its scan done and its `discovered` event sent, so
  that enrichment matches it by its TMDB id and, with the v2 layout, records
  it (`item.json`, with its ids) before its first episode.
- **The episode** is made under the series, its numbers the body's.
- **One file of several episodes in a row** says its last in `episodeEnd`,
  ten at most from `episodeNumber`. Its first episode holds the file, and
  each other is linked to it as the scanner links the episodes a file's name
  numbers (see [One file, several episodes](#one-file-several-episodes)):
  the series' episode of that number, or one made for it when the series has
  none, its scan done and its `discovered` event sent; one with a file of its
  own is left alone (its own file wins), and so is one another's file covers
  already. `covered` lists the episodes the file covers besides its first,
  in episode order. An episode handed over by its `parentId` takes
  `episodeEnd` too, and covers the episodes of its parent's series.
- **A movie** gets a row for each of its ids: it arrives matched, not found
  by its title.
- **Refused (409)**, with `{"error"}` and nothing written:
  - an identity that contradicts what the path was handed over as before: a
    title there of another type; an episode of other numbers, or of another
    series than the identity's; a movie other than the identity's; an
    episode's own id of a source another. A series or a movie is the
    identity's when the first source that finds one finds it, or, when the
    identity finds none, when it holds no other id of a source the identity
    names. The answer has no `itemId`: the title plays the very file that was
    handed over, which is no copy to delete. A title a scan made is answered
    as it is instead ([below](#a-file-a-scan-took-first));
  - a title the library holds already as another item: an episode of that
    series, season and number with a file of its own (a playback row but a
    trailer's), or one another's file covers; a movie the identity finds,
    with a file. Replacing a held title's file is another decision
    (`replaceSource`), never an ingest's. An episode of those numbers with no
    file holds none: the file becomes an episode of its own, as a scanned
    one does;
  - with the v2 layout, a copy of an original the library holds, retired or
    replaced, and the old original itself, kept where another file took its
    place.
- **`itemId` names the other item only when no title plays the file handed
  over**, as the caller may delete it for that one. No title has it at its
  path, and none by another name: the files, originals and extras of its size
  are looked at, links followed, and those kept with no size, 0 or one under
  4 KiB, which can be a link's own. They are looked at again while nobody writes
  the catalog's files, so that a title written before the check ends is seen.
  The reason says to keep the file, and why, and no item is named, also when:
  - whether a title's file is the one handed over cannot be told: its disk is
    not there by the rule a scan goes by (a root missing or empty, a volume not
    mounted), its folder is empty, it lies in no folder of the catalog, or the
    disk answers with an error or not within 2 seconds;
  - more than 5,000 files would have to be looked at, or the catalog is written
    for longer than 2 seconds;
  - what is handed over is a folder, or lies under the packages root;
  - the other item has no file that can be read, nor has the episode that covers
    it: the file handed over may be the only one there is.

  An ingest of a path the catalog holds, and of an old original kept at its
  place, is refused without an `itemId` always. A file is never to be deleted
  for a 409 without one.
- **What a named item does not say.** A title a scan or an ingest makes of the
  file after the answer is not seen. Nor is one that plays it by another name
  and was kept with a size that is wrong: the file changed since and no scan
  met it, or an ingest before this version was told another. To compare those
  every file of the library would have to be looked at on its disk. The files of
  the item named are compared whatever their size.
- **To be made again (503)**, with `{"error"}` and nothing written: someone
  else is changing the title at the path, or removed it, while its file is
  handed over. The same ingest a moment later goes through.

Ingests are taken in one at a time, each in one transaction, and one onto a
file at a time, as `replaceSource` takes one: a series is made once, however
many of its episodes arrive together. Re-ingesting a path with the identity
it was taken in with answers it again, `created: false`, with its series and
the episodes its file covers.

### A file a scan took first

A scan may take a file before it is handed over. Its title is then of the
file's name, and so is what enrichment matched it to by that name. The
identity handed over second takes its place, in one transaction, under the
locks a scan and an ingest take on the path:

- **The title keeps its catalog id**, whatever changes, and with it its
  packages, the collections it is in and what others keep of it.
- **Its ids** are those handed over. The ids its name matched go when the
  identity confirms none of them, or names another TMDB id, and with them the
  texts, genres, credits, trailers and images of that match. Its age rating
  goes at once, also of a title that is locked or was changed by hand: until
  the title is rated by its own certifications it is unrated, and served to no
  one held to an age. An age an admin set (`min_age_override`) stays.
- **Its texts** are the body's, unless the match its name found is the
  identity's, and it is looked up again by its ids: by its TMDB id, or by TMDB's
  title of its IMDb or TheTVDB id, and never by its name again. One TMDB does
  not know keeps the texts it was handed over with. What a
  [details file](#details-beside-the-files) gives of a title stays, unless the
  body locks the title, and the body's name is what the title is called apart
  from its files. A field an admin set [by hand](#a-titles-fields) stays in any
  case, and the answer names it.
- **An episode's series** is the identity's. The series it is in takes the ids
  when it has none, or when the file's name alone made and matched it, for no
  other file; it gets them beside its own when these are of other sources. Else
  the episode moves, to the series that has the identity or one made of it. It
  moves too when the scan made a show the catalog had a second time, by another
  spelling, and its name matched both to one id: to the one made first. A
  series a scan made that is empty then is removed (`removed` is sent), unless
  it is recorded, is in a collection, has extras or was changed by hand.
- **Its numbers, and the episodes its file covers** (`episodeEnd`), are the
  body's, and a later scan leaves both.
- **What a person did stays.** Texts that are locked, or were changed by hand,
  stay, and the title only gets its ids. An id a person matched, one handed over
  before, and one from before migration 073, whose origin nobody knows, are
  replaced by none. An episode that is locked or was changed by hand keeps its
  series and its numbers, and one recorded in the library (`item.json`) its
  series: it takes other numbers within it.
- **A title that may not become what it is handed over as stays as it is**,
  every part of it: the answer is 200, `created: false`, with the reason in
  `notTakenOver`. The file is in the library, and plays, as another title than
  the one handed over: an admin sets it right. Where the library has the title
  handed over with another file, the answer is 409 instead, without an `itemId`:
  the scan's title stays, and plays the file handed over.
- **An extra** a scan took the file for is removed when the file is handed over
  as a title. One that was registered stays.

The answer says what was taken over, any of `ids`, `series`, `numbers`,
`covered` and `texts`, and why something was not:

```json
{"itemId": "8c1cee73-…", "created": false, "seriesId": "f3ab0c45-…", "takenOver": ["series", "texts"],
 "notTakenOver": "the series 5e1f…, which is empty now, stays: it is in a collection"}
```

A title that is looked up again gets a `discovered` event of the source
`handover`, which looks it up and does not send it on: its run goes on as the
scan's event started it. One whose look-up had failed gets a `retry`'s, which
does both. A look-up that runs while the title is handed over notices, and looks
it up again by what it is then.

## Attached subtitles

A title plays the subtitles its package made of its source (a title taken
in without one, the subtitle streams embedded in its original) and the
subtitle files beside its source. A subtitle can also be **attached** to it
once its version is in the library — its package completed, or its original
taken in without one — made from its audio or from another of its
subtitles, or found elsewhere, by an admin, the service account or an addon,
and every player lists and plays it as any other: nothing is encoded or
packaged again.

`POST /api/library/items/{id}/subtitles` attaches one:

```json
{"language": "de", "label": null, "forced": false, "sdh": false, "origin": "provider",
 "format": "srt", "content": "1\n00:00:01,000 --> 00:00:02,500\nGuten Tag\n"}
```

- **`language`, `origin` and `content` are required.** `language` is a BCP 47
  tag (`de`, `en`, `zh-Hans`, `pt-BR`), kept as people's software spells one:
  the ISO 639-1 code where the language has one (`deu` and `ger` are `de`),
  its script and region after it; `und`, `zxx`, `mul` and `mis` name no
  language a subtitle is in. `origin` says how it came to be: `source` (it
  came with the title's file and was not taken in with it), `provider`
  (found elsewhere), `transcribed` (from the title's audio), `translated`
  (from another of its subtitles), `converted` (another script of one) or
  `recognized` (read from one of its image subtitles, PGS or VobSub, by text
  recognition).
- **`content`** is WebVTT or SubRip text in UTF-8, `format` (`webvtt`, `srt`)
  saying which; without it the text does. It is kept as WebVTT: SubRip is
  converted (its numbers go, its times are WebVTT's, the styling of other
  formats it carries goes), a WebVTT file keeps its blocks with its times
  spelled as WebVTT spells them. Text that is not UTF-8, or holds U+FFFD (what
  is left of text that was not), one with no cue, and a cue that ends before
  it starts are refused (422), saying why; a body of more than 8 MiB is 413.
- **`label`** is what a player says of it besides its language. Without
  one, it is `SDH` for one for deaf and hard-of-hearing viewers, `AI` for one
  a model made (`transcribed`, `translated`), `OCR` for one read from an
  image subtitle (`recognized`), both `SDH · AI` or `SDH · OCR`, else none: a
  player names it "German", "German · SDH", "German · AI", "German · OCR". `forced` is a
  subtitle a player shows by itself (signs, a line in another language).

The file is written into the `subs/` folder of the version it follows — the
title's complete version, whose package plays, else the version its file is
taken in to (its original and no package, which the title plays from) — as
`attached-<sha256>.<language>[.forced][.sdh].vtt`, `<sha256>` its bytes'
hash, and its row is the title's subtitle (`com_nalet_katalog_subtitleassets`),
never the default, with its origin, the version it follows, its hash and the
client of the caller's token that attached it (`attachedby`). The answer is
`201 {"itemId", "created": true, "subtitle": {…}}`; the same file of the same
language and flags attached again is the subtitle there is, `200` with
`created: false`. A title with no such version — neither packaged nor taken
in (its file not in the library yet, or a new one since), packaged before the
library, a series — is `409`, saying so; an episode another's file covers
answers for its holder, whose file it is (`itemId`). While the library is
away ([The library](#the-library)) the answer is `503`.

Players reach it as they reach every subtitle of a title: katalog-api lists
the title's rows (`include=subtitles`), chino-api gives each its URL, and
chino-stream serves the file from the library. The package's records stay as
they were written: `package.json` and `checksums.sha256` do not list an
attached subtitle, its name being its check instead — a version's chain
holds with it, and a full verification holds its bytes to its name (see
[The library](#the-library)). When a package is added to a version taken in,
packaging-complete keeps the version, its id and its folder, and the
subtitles attached to it stay with it; a package added and refused goes out
of the record without them.

`GET /api/library/items/{id}/subtitles` lists the title's subtitles, its own
first (`origin: null`, `attached: false`) and then those attached to it,
each with its language, label, format, forced, SDH, origin, the version it
follows and who attached it when; and the version a subtitle is attached to
now (`versionId`, `attachable`: complete, or taken in), or why there is none
(`reason`). With `?fingerprint=true` it reads 128 KiB of the original and
says what subtitle sources match a file by — `original: {sizeBytes, sum64,
labels}`: its size, the 16 hex digits of its size plus its first and last
64 KiB summed as little-endian 64-bit words, and what its name claimed (its
source record's `labels`) — or `original: null` and why (`originalNote`:
deleted after packaging, unreadable).

The answer also says which film or episode the title of its `itemId` is, under
the names of the item events ([events](https://github.com/zaentrum/zaentrum/blob/main/docs/extending/events.md)):
`externalIds`, each source to its id as the catalog keeps them, and of an
episode `seriesExternalIds`, the same of its series, and its `seasonNumber` and
`episodeNumber`. A field the catalog knows nothing for is left out. They are
read at each question, so a title matched to another film is answered with its
new ids at the next one; ids that cannot be read fail the question.

A title **taken in** — no complete version: it plays the original its
version's folder holds, whose embedded subtitle streams chino-stream
extracts as a player asks for one — has those streams for its own too,
listed after its rows of its own and before those attached. The catalog
keeps no row of them: the seam reads them from the original's source record
(`sources/<sourceId>/source.json`, its `streams`), one entry each, in the
file's order:

```json
{"id": "source-0b6c…-4", "language": "zh-Hans", "label": "Chinese (Simplified)", "format": "subrip",
 "forced": false, "sdh": false, "origin": null, "attached": false,
 "embedded": true, "stream": 4, "form": "text", "purpose": "dialogue"}
```

- **`id`** is `source-<sourceId>-<index>`, `stream` the stream's index in the
  file: no row's, and the same as long as the record is, which is written
  once. `embedded`, `stream`, `form` and `purpose` are an embedded stream's
  alone; a row's entry is as it was.
- **`language`** is the stream's language as a tag (else the code its file
  carried; none when that names no language either), with the script its
  `variant` names for Chinese (`Simplified`: `zh-Hans`, `Traditional`:
  `zh-Hant`) and the region it names cleanly (`Latin American`: `419`,
  `Brazilian`: `BR`, `Canadian`: `CA`), where the tag has none of its own.
  `label` is the stream's title, `format` its codec (`subrip`, `ass`,
  `mov_text`, …) and `form` `text`. A stream of pictures (PGS, VobSub, DVB:
  `form` `image` in the record, else by its codec) is left out: an original's
  subtitle streams are served as text, which a picture is not, so a viewer
  has no such subtitle, and a client counting the title's languages must not
  count it.
- **`forced`** is the file's flag, or the record's `purpose` `forced` or
  `signs-songs`; **`sdh`** the file's hearing-impaired flag, or the purpose
  `sdh`. A stream of a commentary or of song lyrics alone (its purpose, or
  the file's flag) is left out: it is no subtitle of the dialogue.

A record that is not there, cannot be read or lists none of the original's
streams leaves the list at the title's rows, and `embeddedNote` says why.
Once a package is added to the version, the package's subtitles are the
title's own, as every complete version's are, and the streams are listed no
more.

`GET /api/library/subtitles/languages` names the languages every title is
to have a subtitle in, as tags, in the order the setting names them:
`{"languages": ["en", "de", "zh"], "from": "packager.language_whitelist"}` —
`subtitles.languages` when it is set, else the packager's language
whitelist, the languages a player shows; none when neither is. Nothing in
it is secret, and any signed-in caller reads it, a viewer's client too; the
title's routes of the seam are an admin's, the service account's and an
addon's.

`DELETE /api/library/items/{id}/subtitles/{subtitleId}` removes a subtitle
attached to the title: one the caller attached (its token's client), or, for
an admin, any; its row and its file go, and the version's `subs/` with the
last file in it. A file something else of the catalog reaches, by whatever path,
or of which that cannot be told, stays, and the log says why. It is `204`,
also for a subtitle the title has not (removed already); one of the title's own
is `409` (a stream embedded in its original too), one another client attached
`403`.

**A new version** of the title made of the same sources carries the attached
subtitles over: their files are copied into its `subs/` and their rows follow
it. A version of another file — the title given a new file — does not, as
its timing may be another's: their rows go with the package's.

## Item events

The catalog's item events (`<KAFKA_TOPIC_PREFIX>catalog.item.*`, keyed by
the item) carry its id, its type, the step they unblock, a status and where
they come from. `discovered` (the scanner's, the ingest's and a retry's),
`packaged` (packaging-complete's) and `removed` (a removal's, of the item as
it was) also name its identities as the catalog holds them, so that a
consumer reconciles what it knows of a title without a lookup:

```json
{"eventId": "9f2b…", "itemId": "8c1cee73-…", "type": "episode", "step": "tmdb",
 "occurredAt": "2026-10-15T08:00:00Z", "source": "ingest",
 "externalIds": {"tmdb-episode": "937631"}, "seriesExternalIds": {"tmdb": "97546", "tvdb": "371572"},
 "seasonNumber": 4, "episodeNumber": 7}
```

- `externalIds` are the item's own, each source to its id as the catalog
  keeps them: a movie's and a series' TMDB id under `tmdb`, an episode's
  under `tmdb-episode`, IMDb's and TheTVDB's under `imdb` and `tvdb`;
- of an episode, `seriesExternalIds` are its series' (its parent's, or its
  season's series'), and `seasonNumber` and `episodeNumber` its numbers.

Each is left out when the catalog knows none, so the event of a title not
matched yet is the envelope it always was; identities that cannot be read
are left out too, said in the log, and the event goes.

## Step facts

`<KAFKA_TOPIC_PREFIX>catalog.step.ended` says how each step of a title or an
extra ended (`facts/v1` of the schemas), keyed by the title or the extra. A
step ends `done`, `skipped`, or `failed` with no attempt left; a failed run
that is retried, and a step that does not apply, are no end. A fact names the
step, the outcome and a reason code, never a path, a file name, an error text
or a person, and it starts nothing.

```json
{"eventId": "92c4…", "itemId": "3c9d1f6e-…", "type": "movie", "externalIds": {"tmdb": "100004"},
 "occurredAt": "2027-01-05T11:30:00.123456Z", "source": "katalog-manager",
 "step": "package", "outcome": "done", "reason": "complete", "attempt": 1, "versionId": "b7f2c9a4-…"}
```

The database writes each fact in the transaction that ends the step
(`db/migrations/088_step_facts.sql`, without which the service does not
start), and one instance sends them, those of a title in their order. A fact
is sent at least once, each time with the same `eventId`. Every fact's
`occurredAt` is in UTC with six digits of the second. While the bus or
the topic is away its facts wait, at most 7 days; the log says how many were
dropped after that. Without `KAFKA_BROKERS` none is written. Facts that were
waiting when a backup was taken are sent again after it is restored.

A worker says why a step ended with `reasonCode` in its report
(`PUT /api/analyze/items/{id}/steps/{step}`, and
`PUT /api/analyze/extras/{id}/steps/{step}`); where it names none, the reason
is read from the status and the error. `POST /api/analyze/items/{id}/fail`
takes `reasonCode` too, for the `scan` step it fails: an analysis that breaks
as a whole is that step's one fact. A transcode reported `skipped` with
`not-video` ends the package step the same way, and the title is not taken
in.

## Facts of originals, versions and scans

Three more topics say what became of an original, how a full check of a
version ended and how a scan did, written and sent as the step facts are
(`db/migrations/089_other_facts.sql`, without which the service does not start).
Each topic is sent by itself: one that is missing or slow holds up no other.

`<KAFKA_TOPIC_PREFIX>catalog.original.settled`, keyed by the title, or by the
extra whose original it is:

| `outcome` | when | names |
|---|---|---|
| `retired` | an original was deleted | `sourceId`, `versionId` of the version whose package stands for it, `by`: `policy`, or `admin` for an admin's list |
| `held`, `released` | a hold was set or let go, where that changes anything | `by`: `admin` or `automation`; `sourceId` where an admin decided on a superseded original alone. A hold of a series is one fact, not one for each episode. Where an automation lets go of a series of which somebody else holds an episode still, each episode let go has a fact of its own, and none names the series |
| `kept` | the deletion gate keeps an original a run was to delete, once for each change of why | `sourceId`, `reasons`: the gate's codes |

A dry run, and a page that shows what the gate says, tell nothing. Once the gate
lets an original go, its file is another (its hash, or its size where a hash
is missing), or an admin accepts a superseded one, the same reason after that is
told again. `released` takes back a `held` and nothing else: what the gate said
last of an original (`kept`) still stands after it. An original the gate kept
before the service was updated to tell these facts is not asked again until
something changes, and is told then. An extra's fact names `extraId` and
`parentId`. A title taken over into the library, or a takeover that is reverted,
tells nothing.

The codes of `reasons` are the gate's names of what a package lacks (`hdr`,
`subtitleLanguages:de`, `audioTrack:2`, …), the contract's of what no person's
word lets go (`package`, `records`, `duration`, `copiedPicture`, `sources`,
`soundStart`, `pictures`, `interlaced`, `closedCaptions`), and of what is not
known: `closedCaptionsUnknown`, `fieldsUnknown`, `subtitlesUnknown`,
`tracksUnknown`, `streamsUnknown`, `noRecord`, `gateFailed`. `surround` is also
an original with surround sound whose package has none. All are in
`internal/library/kept_codes.go`; a new name of the gate needs a line there.

`<KAFKA_TOPIC_PREFIX>catalog.version.verified`, keyed by the title, names the
`versionId` and is `whole` wherever a full check is noted, and `broken` where one
found a file missing, changed or too many. A check that could not be made, and a
quick one, tell nothing. Nor does one that ran while the library's volume was
away: its storage's mark says so, or the library's folder holds neither
`movies/` nor `series/`, or a file the check missed is there when it is looked
for once more.

`<KAFKA_TOPIC_PREFIX>catalog.scan.finished`, keyed by the scan, is `done` or
`failed`, once for a scan, also for one whose process ended. `scanId` is the
job's id, `added` the files it added and `known` the files whose title the
catalog had. A scan that failed says what was written by then: `known` is
counted at a scan's end alone.

Three facts are left out where they can't be written, and the log says so, once in
ten minutes at most: a deleted original's (`retired`), a version's `whole` and a
scan's end. What they tell stays written. Each waits 2 seconds at most for a lock
on the facts' table. A `kept`, a `held` and a `released` are written with their
change or not at all, and a `broken` one is left out with a line in the log.

That does not keep every deletion from being undone by what goes with it, and
the file is then put back: for a title's own original the end of its `retire`
step, a step fact written at the same commit, which stays as it is; and for any
original a statement that is cancelled or a connection that is cut.

## Facts of matches

`<KAFKA_TOPIC_PREFIX>catalog.item.matched`, keyed by the title, says that a movie
or a series got its first match (`outcome`: `matched`) or another one
(`changed`), whoever made it (`by`: `admin`, `automation` or `enrichment`): the
reference ids it has (`after`) and had (`before`, left out of a first one), by their
source. It names no title's name. The database writes it with the match
(`db/migrations/092_match_whole.sql`), one for each, and sends it as the step
facts are sent. The same id again tells nothing, nor does a match by an IMDb id
alone. Where it can't be written the match is made all the same, and the log
says so; it waits 2 seconds at most for a lock on the facts' table.

`<KAFKA_TOPIC_PREFIX>catalog.file.wrong`, keyed by the title, says that an admin
called a title's file another movie or episode than it was matched to (`outcome`:
`other`) or a part of it (`part`): the ids of what is missing then (`missing`, an
episode's its series' with `seasonNumber` and `episodeNumber`), whether the title
stays in the catalog (`kept`), and the file's `sourceId` where the title has one
file and it is known. It is written in the transaction of the match, of the answer
or of the removal, and is an error of it where it can't be. `identify` writes it
after its `catalog.item.matched`; the bus keeps no order between two topics, so a
reader goes by `occurredAt`. A removal tells one of each episode that loses its file
by it. No later answer takes one back. A server of the release before does not send
this topic: while one still runs and has the sender's lock these facts wait.

## Facts declared

The capability descriptor names these six topics under `facts[]`, each with its
`label`, the kinds of data it holds and the path of its schema. The schema,
`/.well-known/zaentrum-facts/<name>.json`, is the fact's JSON Schema in one
piece: what the envelope's schema says stands where it was referred to, and
`examples` holds the examples of `facts/v1`. The copies of `facts/v1` are in
`internal/facts/schema`, kept by hand. The other item topics
(`<prefix>catalog.item.…`) are not declared: they start the workers too.

## Extras

An extra is bonus material of a movie or a series: a trailer or a teaser
that is a file of its own, a featurette, a making-of, a deleted scene, an
interview, a gag reel, a short, anything else (`other`). An episode has
none; its series has, and a series' extra may name a season. An extra is
no item and no playback asset of one: it is packaged on a chain of its own,
from its own file, into `packages/extras/<aa>/<extraId>/` of the package
store, never into its title's package, and a viewer is served it beside its
title (katalog-api lists the extras that play under `include=extras`).

### Taking an extra in

`POST /api/extras` (an admin, the service account, an addon) and GraphQL
`addExtra` (an admin) take a file in as an extra:

```json
{"itemPath": "/var/lib/katalog/media/BigBuckBunny_320x180.mp4",
 "path": "/var/lib/katalog/extras/big-buck-bunny/trailer.mov",
 "kind": "trailer", "title": "Trailer", "language": "en"}
```

- **The title** is named one way: `itemId`, `itemPath` (the path of its
  file, its primary asset, which a demo's reset keeps where it changes ids)
  or `tmdbId` with `itemType` (`movie` or `series`). It is a movie or a
  series.
- **`seasonNumber`** is only a series', and only of a season it has
  episodes of.
- **`path`** is an absolute path of an existing video file under the media
  root, `LIBRARY_ROOT` or `EXTRAS_ROOT` or in a folder added to a library,
  never under the package store, never a link that leads out of those, and no
  title's own file.
- **`kind`** is one of `featurette`, `behind-the-scenes`, `making-of`,
  `deleted-scene`, `interview`, `trailer`, `teaser`, `gag-reel`, `short`,
  `other`; `title` is the kind's name when omitted ("Trailer"); `language`
  is BCP 47 or an ISO 639-2 code.
- **The file's size and quick hash** are stored with it: `sha256:` and the
  SHA-256 of its first 64 KiB, its last 64 KiB and its size as a big-endian
  uint64, the library's `qh1`, which tells the file after a move.
- **Idempotent on the file:** the same file again for the same title is its
  extra (`created: false`); for another title it is refused. A removed
  extra's file may be taken in again, as a new extra.
- **A file that goes meanwhile** is made no extra of (400).

The answer is 201 for an extra taken in, 200 for the one the file was
already:

```json
{"extraId": "1b5c2a8e-…", "itemId": "ea886f9b-…", "created": true, "kind": "trailer",
 "title": "Trailer", "state": "queued"}
```

A refusal says why, with its status: 400 `EXTRA_REFUSED`, 404 `NOT_FOUND`
for a title there is not (a Job may wait for the scan that makes it), 409
`EXTRA_CONFLICT` with the extra in the way, 503 on a catalog without
migration 039:

```json
{"error": "/var/lib/katalog/extras/…/trailer.mov is extra 1b5c2a8e-… of item ea886f9b-… already",
 "code": "EXTRA_CONFLICT", "extraId": "1b5c2a8e-…", "itemId": "ea886f9b-…"}
```

GraphQL's `addExtra` takes the same arguments and answers
`{created, extra}`; a refusal is an error whose `extensions.code` is the
code. An item's `extras` lists them as a viewer sees them (by `sortOrder`,
none last, then as they were taken in; `removed: true` the removed ones
too), each with its state, its package and whether it plays (`playable`).

### Its packaging

An extra waits to be sent (`pending`), and its trigger goes at once when
the service has an event bus:

```json
{"eventId": "9f2b…", "extraId": "1b5c2a8e-…", "parentId": "ea886f9b-…", "type": "extra",
 "kind": "trailer", "step": "transcode", "status": "queued", "occurredAt": "2026-10-06T08:00:00Z",
 "source": "api"}
```

on `<KAFKA_TOPIC_PREFIX>catalog.extra.queued`, keyed by the extraId. It
names no `itemId`: an item worker pointed at the topic by mistake skips it.
A trigger after a failed run is a retry (`"status": "retry"`, `"source":
"retry"`). The transcoder encodes the extra with its extras ladder and
announces it on `catalog.extra.transcoded`; the packager packages it and
reports its package. The workers' protocol:

- `GET /api/analyze/extras/{id}` is the extra's record, 404 for one there
  is not and for a removed one (a worker skips it):

  ```json
  {"id": "1b5c2a8e-…", "type": "extra", "parentId": "ea886f9b-…", "parentType": "movie",
   "parentTitle": "Big Buck Bunny", "kind": "trailer", "title": "Trailer", "language": "en",
   "seasonNumber": null, "path": "/var/lib/katalog/extras/big-buck-bunny/trailer.mov", "state": "queued"}
  ```

- `PUT /api/analyze/extras/{id}/steps/{transcode|package}` takes the body
  an item's step takes, `{"status": "in_progress|done|not_applicable|failed",
  "error": "…", "details": "…"}`, and answers `{extraId, step, status,
  state}`: the transcode's start is `transcoding`, its end (`done`, or
  `not_applicable`: the packager packages the source as it is) `transcoded`,
  the package's start `packaging`; the package's end says nothing, as
  packaging-complete makes the extra ready. A failed run (a package's too
  that fails before it says it started) counts a failure: `pending`, sent
  again a backoff later, while the retry policy has attempts left, else
  `failed`. A report of a run the extra is past (a transcode's end after
  its package began, a failure after `ready`) changes nothing. 404 for an
  extra there is not or a removed one, 409 for one whose file is missing,
  400 for a step or a status an extra does not have.
- `POST /api/extras/{id}/packaging-complete` takes the package's manifest
  (an item's with `"type": "extra"`, the extraId as `itemId`, `parentId` and
  `extraKind`; no trickplay) and answers `{"extraId", "itemId", "packaged":
  true, "durationMs"}`. The extra is `ready`, its failures over, and keeps
  its package's folder (`packages/extras/<aa>/<extraId>`), how long it
  plays, its top rendition's codec and size, the highest `BANDWIDTH` its
  master playlist names (the top rendition's bit rate when the playlist
  cannot be read) and its size. It is announced on `catalog.extra.packaged`
  in the shape of an item event of its title, never on
  `catalog.item.packaged`, which says the title itself became watchable:

  ```json
  {"eventId": "…", "itemId": "ea886f9b-…", "type": "movie", "step": "extra", "status": "done",
   "occurredAt": "…", "source": "katalog-manager", "extraId": "1b5c2a8e-…", "kind": "trailer"}
  ```

  A manifest of another package, or one without video, is refused (400),
  and the packager fails its step. A missing extra's package is recorded
  and kept for when the file is back, not announced.

An extra plays once it is packaged, until it is removed, unless it is
hidden or its file is missing. A package made again plays the old one
until the packager swaps the new one in.

### The sweep, re-encoding, removal

Every `KATALOG_RETRY_INTERVAL` the sweep, by the `KATALOG_RETRY_*` policy:

- **reaps** an extra stuck in its packaging, counting a failed run: one
  queued with no transcoder started within 24h, or transcoding with its
  transcoder silent for 2h, or packaging with its packager silent for 2h,
  goes back to `pending` before anything is sent again, so its chain runs
  again from the transcode; one transcoded with no packager started within
  24h stays transcoded, and the transcoder is sent a trigger that is no
  retry, which has it announce the transcode again;
- **sends** the triggers due, claiming each extra once (`FOR UPDATE SKIP
  LOCKED`), so two instances never send one twice;
- **deletes** what the package store holds of an extra removed a day ago:
  its package, the ones it replaced and kept for their grace, and the
  transcoder's handoff left in `_inbox/extra-<id>/`.

Without an event bus extras wait, pending, and only the removed packages
are deleted. `packageExtra(id)` and `packageExtras(itemId)` package an
extra, or every extra of a title, again with the pipeline's current
settings: it leaves `ready` for `pending`, its failures cleared, and its
trigger goes; one in its packaging within its timeout is left alone, and so
is one whose file is missing until the file is back. `reencodeItem` leaves
a title's extras alone, and so does `identify`. `removeExtra(id, reason)`
removes an extra: it stays, removed (who, when, why), plays no more, and
its package is deleted a day later; one recorded in the library is
refused, as its record, written before the database, is retired by an
`extra-removed` event of its own. Deleting a title deletes its extras;
with `deleteFiles` their files under the media root, in a library's folder or
under `EXTRAS_ROOT` go too (a library record's is written once and stays),
with `deletePackages` their packages and handoffs. An extra whose transcode or
package runs refuses it (`ITEM_BUSY`), as the title's own do.

`deleteItem` of a series takes its seasons and every episode, under it or
under a season; of a season its episodes. All that can refuse is asked first.
Then the items go one at a time, the episodes, the seasons, the series, each
with its files and its row in one short transaction that holds the item's
lock: whatever ends a removal on its way (`REMOVAL_UNFINISHED`), what is left
is a smaller series, whole, and `deleteItem` asked again finishes it. A second
removal of the series, or of one of its items, is refused meanwhile; the items of
other titles' removals with `deleteFiles` wait for each other's turn, 5 seconds
at a time: the first item of a removal is refused then (`ITEM_BUSY`), nothing
removed, and a later one waits six times before the removal ends there. Such
removals hold half of the service's database connections at most; more of them
wait as long for a place. A removal whose caller has gone before anything was
deleted deletes nothing; after that it runs to its end.
`removalPreview(id)` says before what would go, and names the titles whose
package is the only copy (`onlyCopies`), the episodes that stay and lose
their file (`unlinked`) and what would stay on disk, and why (`kept`);
`deleteItem` asked with its number of episodes (`expectedEpisodes`) is refused
when another number would go (`EPISODES_CHANGED`). An item the database gives
up as a deadlock before a file of it went is tried three times: the first is
then refused (`CATALOG_BUSY`), nothing changed, a later one ends the removal.

A removal deletes a file only where it was checked: its path, with the links of
its folders followed, must lie in its root. A file something else of the catalog
reaches (another title, an extra, an original, a subtitle), by whatever path,
stays, asked for as `deleteOldFile` does (see
[Replacing a title's file](#replacing-a-titles-file)), and once more as it
goes: `errors` and `kept` name the item that has it. A package folder stays with
such a file in it, whoever's folder it is, as an original's own version folder,
and is named too. Where it cannot be told of a file of the catalog what it leads
to, it may be any file: a removal with `deleteFiles` is refused then before a row
goes (`FOLDER_NOT_THERE`, naming up to five such titles, each with its path and
what puts it right, and how many more there are), and once such a place
comes up on its way, before the next item goes. One place is enough, until it is
put right: its disk mounted, the folder deleted that was left empty, or the title
removed whose file is gone. An original the packager has
moved into the folder it makes a version in is looked for there, and refuses
nothing. While others write the
catalog's files all the while, an item is refused (`ITEM_BUSY`) before a file of
it goes. The empty folders it prunes end at a link, at the root and at a library's folder. A
folder (`NFS_ROOT`,
`PACKAGES_ROOT`, the library's roots, a library's added folder) that is missing
or empty while the catalog has files in it that would be deleted counts as not
mounted: nothing is removed (`FOLDER_NOT_THERE`), unless the removal is asked to
leave those files alone, or a removal left the folder empty since the service
started. So does a library's added folder on a volume that is not mounted, for a
file in no other folder whose path holds the folder's own. Another folder a disk
is mounted on is not known. A worker's report of
a title that is gone is answered 404.

With the `v2` layout a removal that keeps the files puts an original back where
it arrived, out of its version's folder or out of the packager's staging folder,
where a run had just moved it (by the packager's note). A folder with a file in
it that may be an original stays, said in `errors`. The original is put back by
a hard link, which fails on a name there already, then loses its name in the
folder: it takes no file's place, and where the file system makes no such link
it stays in its folder, named in `errors`. So does one whose place, where it
arrived, leads through a linked folder into what the library, the packager or
the package store keeps, and a package's folder in which a kept file lies so
stays too, with either layout. An original a service that ended left under
`<name>.removing` in its folder is counted and removed, or put back, as the
original it is. Before any package's or title's folder is deleted, with either
layout, it is renamed `.<name>.removing` beside its place and looked at once
more; what came into it since keeps it. One left so by a service that ended is
counted by `removalPreview` as the package it is, an original of the title in it
as a file; the next removal deletes it, and one without
`deletePackages` puts it back in its place and says so. When the title was
packaged again meanwhile both folders stay, each named. One left behind the link
that is a series' folder is not put back, and is named. A title whose package is
the only copy is logged, by id and name, before the package goes; one whose
package stays is not among the `onlyCopies`.

With `deletePackages` the title's own handoffs go too: the one in the package
store (`_inbox/<id>/`) and, with the `v2` layout, the one in the work folder
(`.work/inbox/<id>/`), also of a title that has no folder in the library. A
handoff that holds a file with no name a transcoder gives (see below), or a
folder that cannot be read, stays whatever the removal was asked to delete,
also an extra's: `removalPreview` says so in `kept`, the removal in `errors`.

In a title's folder only what is the title's goes: the files the catalog has of
it, and those with a name a worker or the catalog gives there (see below).
Anything else keeps the folder whole, whatever the removal was asked to delete:

- in a series' folder the folder of an episode the removal does not take: one
  the catalog does not have, never read in or removed before with its package
  kept, or one of another item;
- the folder of another id in a film's or an episode's folder;
- a folder in `versions/`, `extras/` or `sources/` by an id the catalog has no
  version, extra or original of the title by, whatever the files in it are called;
- a file by any other name, an original the catalog does not know among them;
- a link, which is not followed either; only a series' folder that is itself a
  link to a folder of the library, and to no other id's, goes with what lies there;
- what cannot be read.

`removalPreview` names each in `kept` before anything is deleted, and the removal
in `errors`, once each: every such folder by itself, and one no worker makes (a
season's, say) too, and of the files in one folder the first five and how many
more there are. It refuses nothing and stops nothing: the titles go from the
catalog, and are not to be removed again. A file replaced under the same name
between the preview and the removal is deleted: it is known by its name. A
series' folder that stays keeps the series' record beside the unknown episode,
which says whose it was, and is `UNKNOWN` in the list below.

### What a removal leaves behind

A transcoder or a packager that was at work on a title when it was removed can
write its handoff or its package after the removal. `leftovers` lists what
lies on disk of titles and extras the catalog has no more, and
`removeLeftovers(titleId)` deletes those of one title. Nothing is deleted by
itself, and the list changes nothing.

Looked at are the folders named by an id, or `extra-<id>` in an inbox, in:

- the package store: `_inbox/`, and `movies/`, `shows/`, `music/`, `items/`,
  `other/` and `extras/` with their folders of two characters, the packages a
  package replaced (`<id>.old-<stamp>`) among them;
- with the `v2` layout: `.work/inbox/`, and in the library `movies/` and
  `series/`, with the episodes of a series that stands.

A folder a removal that was cut off left aside (`.<id>.removing`) counts as
its id's. A folder of a title or an extra the catalog has is never listed.
Each row names the title, when it was removed, the kind (`HANDOFF`,
`PACKAGE`), the path, the size and a state; `detail` says more where there is
more to say. Only a `REMOVABLE` folder is deleted. The first state that holds,
in this order, is the folder's:

| `state` | the folder |
|---|---|
| `LINK` | is a link, lies behind one, or has one in it |
| `UNREADABLE` | could not be read whole |
| `UNKNOWN` | is named by an id the catalog has no removal of (it may be another catalog's, or one the catalog forgot), or is a series' folder with an episode's in it that the catalog neither has nor removed |
| `IN_USE` | holds a file a title of the catalog has, or one is named in it |
| `ORIGINAL` | holds a file with no name a worker or the catalog gives (below), which may be an original; `detail` names it |
| `RESTORABLE` | is a package's, and holds an `item.json` or a `metadata.json` written after the removal, an attached subtitle, or a source's copy of a subtitle file: it can be taken in again, or holds what no worker makes again |
| `KEPT` | holds, or is, something not written after the removal: kept when its title was removed, by the removal's choice or because it could not delete it. Of a handoff this holds only where the removal was not asked to delete packages, or what it was asked is not known; a handoff older than a removal that was asked is a leftover. Times within ten minutes of the removal count as before it: the storage's clock is not the database's |
| `WRITTEN` | was written within the step's timeout, or another folder of the same id was: a worker may still be at it. A handoff waits the transcode's timeout, a package the package's (`KATALOG_STEP_TIMEOUTS`) |
| `REMOVABLE` | is of a title or an extra the catalog removed, and nothing above holds |

The names, from the workers' and the catalog's code:

- a handoff: `prepared.mkv`, `v<n>.mkv`, `renditions.json`, each also
  `.partial`, in the folder or in its `first/` or `again/`; `.transcoder-*`;
- a package: `manifest.json`, `.complete`, `.failed`, `.packaging`,
  `hls/master.m3u8`, a rendition's `hls/<v|a|s><n>/` (`init.mp4`,
  `seg-<n>.m4s`, `seg-<n>.vtt`, the playlists), `subs/<n>.<ext>`,
  `subs/fonts/`, `trickplay/`, and the same under `.next/`; an entry replaced
  (`.old-<stamp>`) or being written (`.tmp`) counts as its name;
- in the library's record: `item.json` and its `checksums.sha256`,
  `metadata.json`, `metadata/`, `events/`, a source's record and subtitle
  copies, a version's and an extra's record and chain, and their packages; in the packager's staging folder, which a
  removal deletes and the list leaves out, the same under `version/`, `extra/` and
  `source/`, beside `.packaging` and `.original`. A version's folder holds only its
  record and chain beside its package's folders, as a removal asks of it too.

A file an operating system drops into a shared folder is left out, and so is what
it or a NAS keeps in a folder of its own there (`@eaDir`, `.@__thumb`, `#recycle`,
`.AppleDouble`), but for a film, a sound or a subtitle by its extension. A worker
that comes to write under another name keeps its folder until the name is
listed (`internal/itemactions/workernames.go`).

A package's folder that a removal left aside, cut off, holds what was written
before the removal and is `KEPT`, as are the package folders a removal could not
delete: those are removed by hand.

The title's removal is told by the deletion log. Migration 077 keeps two things
beside it, written in the removal's transaction: the extras that left with the
title, and whether the removal was asked to delete packages. So the folders of
an extra whose title was removed before that migration are `UNKNOWN`, and a
handoff older than such a removal is `KEPT`.

What `removeLeftovers` deletes, it deletes as a removal deletes a package
folder, and judges each folder anew as it goes, by everything above: right
before it goes, and once more after it is taken out of its place (renamed to
`.<id>.removing` beside it), where no worker finds it. What may no longer go
stays, and is in `kept` with its state now: a file put in since, an id the
catalog has taken in again, a folder made again in its place (`WRITTEN`), a
folder above that became a link (`LINK`). It goes back to its place, never over
what was made there meanwhile; where it cannot, it stays aside, `kept` names it
there, and the list finds it again, as it does one a removal that was cut off
left aside. It looks only where the id can lie, and says in `unread` what it
could not read there.

No removal deletes a folder, of leftovers or of its own, through a folder above
it that became a link after the folder was looked up.

The list's cost grows with the store: every page, also one of a single id's,
lists the folders in the places above and walks each folder of the ids on the
page; a title's id with no removal, and an episode's, also has every series'
folder listed.

```graphql
{ leftovers(first: 50) { total unread rows { titleId title removedAt kind path sizeBytes state detail } } }
mutation { removeLeftovers(titleId: "…") { removed bytes unread kept { path state detail } } }
```

From a terminal: `zae catalog leftovers` and `zae catalog leftovers remove <id>`.

### The scanner's convention

Behind the setting `extras.scan` (`true`, `on`, `yes` or `1`; off by
default, so a library does not start packaging its bonus material by
itself) the scanner takes a file in as an extra of a title when:

- its name is the name of the title's file in the same folder, then a kind
  and a label maybe: `<stem><sep><kind>[<sep><label>].<ext>`, the
  separators `-`, `.`, `_` and space, the longest stem winning
  (`Sintel-trailer.mkv`, `Sintel - Behind the Scenes - Music.mkv` beside
  `Sintel.mkv`); the kinds `trailer`, `teaser`, `featurette`,
  `behind the scenes`/`behindthescenes`, `making of`/`makingof`,
  `deleted`/`deleted scene`, `interview`, `gag reel`/`bloopers`, `short`,
  `other`/`extra`;
- it lies in a folder of extras (`trailers/`, `teasers/`, `featurettes/`,
  `behind the scenes/`, `making of/`, `deleted scenes/`, `interviews/`,
  `bloopers/`, `extras/`) whose parent holds the one title's file;
- its name is a kind alone (`trailer.mkv`, `teaser-2.mp4`; not a word that
  may be a film's name, as `short` or `other`), or names a trailer as the
  scanner always took one (`… - trailer.mkv`), beside the one title's file;
- it lies in a show's folder of extras: `series/<Show>/trailers/` is the
  series', `series/<Show>/Season 01/extras/` its first season's, of the one
  series the episodes under `series/<Show>/` belong to.

Anything ambiguous (a flat folder of many titles, two series) is skipped
and said in the log; such a file is no item either. A file found at a new
path with the size and quick hash of an extra of its title whose file is
gone is that extra moved, and keeps its id and its package. After a walk
that went through, an extra the scanner took in whose file is gone is
`missing` and hidden, until it is back. A trailer once scanned as a title of
its own stays that title's file: remove the title, and the next scan takes the
file as its film's extra. With the setting off, a file the scanner
always took for a trailer is skipped and no extra is taken in. Whatever the
setting, the scanner writes no trailer asset rows (`kind = 'trailer'`) any
more, and deletes the one a file it meets has.

## The list of titles

`titles` is a page of the catalog's items, filtered, sorted and counted, as
[the console's chapter](https://github.com/zaentrum/zaentrum/blob/main/spec/catalog/console.md)
sets out; `items`, the newest first from an offset, stays beside it.

- **Filters**: `search`, held by the title, the sort title or the original title whatever its case
  (the two lowercase sigmas of Greek are one), every character taken as it is;
  `type`, `genre`, `year`, `hasOriginal` and `missing` as `items` takes them;
  `library`, a library's id; `match`, `MATCHED` (the title has TMDB's id),
  `NOT_MATCHED` or `BY_HAND` ([described by hand](#described-by-hand)). An
  episode's match is its series'. `missing` reads a title's own file: a series
  and a season have none, so an episode whose file is gone is picked and its
  series is not (but see the view of the series).
- **Views** (`view`, left out every item; it narrows together with `type`):
  `MOVIES`; `SERIES`; `OTHER`, every item that is neither, but for the episodes
  and seasons of a series. With `SERIES`, `search` also picks a series one of
  whose episodes holds the text, and `missing: true` the series with an episode
  whose file is gone, `false` those with none; `genre`, `year`, `library` and
  `match` are the series' own.
- **Orders**: `ADDED` (the default), `TITLE` (the sort title, else the title,
  in ICU's root collation, whatever the database's), `YEAR`, `ORIGINAL_SIZE`,
  `PACKAGE_SIZE`, and with the view `SERIES` alone `SEASONS`, `EPISODES`,
  `READY_EPISODES`, `GONE_EPISODES` and `EPISODES_SIZE`, the series' numbers
  below; `descending` left out puts the newest, the largest and A first. An
  item without the value comes last either way, and items that tie keep the
  order they were added in.
- **Pages**: `first`, 1 to 200 rows, else 50, after `after`, a `nextCursor` of
  the same filters and order. A cursor names the last row, not a place in the
  list, so what is added or removed meanwhile neither repeats a row nor skips
  one. A title whose title or year changes between two pages can be missing or
  come twice in the list by it, and so can one whose size on disk changes in a
  list by size. Any other value is refused with why, a cursor with the code
  `BAD_CURSOR`. `total` counts every item the filters match.

`GET /api/manage/titles.csv` takes the same filters and order by the same
names and answers every item they match: `title`, `type`, `year`, `library`
(its name), `match`, `has_original`, `original_bytes`, `package_bytes`,
`packaged`, `status` (the pipeline's), `added` (RFC 3339, UTC), `id`; empty
for a fact an item doesn't have, and a `'` before a text a spreadsheet would
take for a formula. A parameter it doesn't know is refused, so that a filter
named wrongly never answers every item. It is written as it is read, from one
view of the catalog, and cut off rather than ended short. The file is
`titles-<UTC time>.csv`.

With `view` the file has the view's columns and name, and its `status` is the
title's (`catalogStatus`, below) in place of the pipeline's:

| `view` | Columns | File |
|---|---|---|
| left out | `title`, `type`, `year`, `library`, `match`, `has_original`, `original_bytes`, `package_bytes`, `packaged`, `status`, `added`, `id` | `titles-…` |
| `MOVIES` | `title`, `year`, `library`, `match`, `has_original`, `original_bytes`, `package_bytes`, `packaged`, `status`, `added`, `id` | `movies-…` |
| `SERIES` | `title`, `year`, `library`, `match`, `seasons`, `episodes`, `ready`, `files_gone`, `size_bytes`, `status`, `added`, `id`, `missing_episodes` | `series-…` |
| `OTHER` | as left out | `other-…` |

With view `SERIES` it takes `gaps` too, and `sort=GAPS`; `missing_episodes` is
the series' `gapCount`, empty where the number is unknown ([Episode
lists](#episode-lists)).

An item says more of itself, read for a page of items at once:

- `catalogStatus`, the title's status, the first of these that holds: `FAILED`
  and `PARTLY_FAILED` (the pipeline's `failed` and `partial_failure`),
  `FILE_GONE`, `RUNNING` (`processing`), `WAITING` (`queued`, or a title
  without a step), `DONE` (`complete`), `NOT_APPLICABLE` (no step applies; of a
  title whose steps are all skipped or not applicable, `overallStatus` says
  `pending`). A series' is the first of this order any of its episodes has; a
  series without an episode has its own pipeline's.
- `fileGone` and `ready`, of a movie and an episode: its file is gone, and it is
  packaged; an episode another's file covers takes both from that one.
- `seasonCount` (the season numbers of 1 or more its episodes have),
  `readyEpisodeCount`, `goneEpisodeCount` and `episodeBytes` (the originals and
  packages of its episodes, a shared file once; null where nothing is
  recorded), of a series. `episodeCount` counts its episodes.
- `series`, `previousEpisode` and `nextEpisode`, of an episode of a series: by
  season and episode number, the episodes without a season after the numbered
  seasons, the specials (season 0) last.

A page of the order by `ADDED` or `TITLE` is read from an index
(`db/migrations/067_title_pages.sql`), built `CONCURRENTLY` in the background
after startup. The list needs a PostgreSQL built with ICU, as the official
images are.

## Libraries

A library is a named part of the catalog ([The
library](https://github.com/zaentrum/zaentrum/blob/main/spec/catalog/library.md)).
A movie belongs to one of the kind `movies`; a series, its seasons and its
episodes to one of the kind `shows`; an item of another type to none.

- **The first library** of a kind is the one that has the default folder, the
  scan root. A catalog that holds titles gets “Movies” (`movies`) and “Shows”
  (`shows`) at its first start with migration 061, each only if it holds a
  title of the kind, with the scan mode `manual`. From then on the catalog
  makes the first library of a kind when a scan meets a file of the kind, or
  a title of it is made, and there is none: with the scan mode of the other
  first library, else `watch`. Where the name or the id is taken it adds the
  next free number (“Movies 2”, `movies-2`).
- **A title gets its library as it is made**, by a trigger of the catalog
  (`item_placed`), whoever makes it — the scanner, `POST /api/ingest`,
  `createItem`, a service from before 061 that runs beside this one: a season
  or an episode its parent's, any other the first of its kind.
- **In a folder added to a library** the library's kind says what a video file
  is: in a `movies` library's a movie, whatever its name; in a `shows`
  library's an episode of the show its path names, and one whose name numbers
  no episode is passed over (`no-episode-number`). A series is found by its
  name within its library. The folder may lie inside the default folder or
  outside it, on the `media` volume (`/var/lib/katalog`) or on a further one
  (`MEDIA_VOLUMES`, `LIBRARY_VOLUMES`); with the v2 layout only inside the arrivals. No volume may
  mount a part of another one: the folders above that part are not seen there, so
  a folder in it is not known to lie in the other volume's folder. One that is
  or holds the default folder says nothing. A file the catalog knows keeps its
  kind, its series and its library. A folder that is not there, or is empty as
  one nothing is mounted at, changes nothing of what the catalog knows of it.
- **A path in a library's folder** is taken wherever one under the media root
  is, with the legacy layout: a file handed over (`POST /api/ingest`, whose
  title is that library's, and is refused when it is of the other kind), a
  title's new file (`replaceSource`), an extra's file (`addExtra`), and the
  files a removal deletes. A file handed over by a path through a link is of
  the library whose folder holds it, not of the one the path reads as. A file
  in no library's folder stays when its title is removed, and the removal says
  so; while a library has a folder on a volume that is not mounted, a title
  whose file may lie there is not removed with its files (`FOLDER_NOT_THERE`).
  With the v2 layout these stay held to the arrivals.
- **Names in a library's folder**: its own name makes nothing in it an extra
  (a library may lie in a folder `Interviews`), and a folder in it whose name
  begins with a dot is passed over, as a volume's trash is.
- **A folder is given to a library** with `addLibraryFolder`, or with
  `createLibrary` as its first, by its volume and its path there
  (`archive:/films`), and taken out with `removeLibraryFolder`; `folderChoices`
  lists the volumes and their folders, each with whether a library may be given
  it and why not. It has to be there and readable, inside its volume with every
  link followed, no place of the platform's own (packages, extras, the library's
  record, the work folder) and none that holds one, and apart from every other
  added folder; with the v2 layout inside the arrivals. A library has 20 at
  most. The default folder may be given to a library of a kind that has no
  first one. Nothing on disk changes, and no title, but with `moveTitles`: then
  the movies, or the series whole, already made from files in the folder move
  into the library. Two paths are one folder when the disk says so, through a
  link, by another volume or in another spelling; one inside the default folder
  is kept by the volume and the path it has there. A place that can't be read to
  compare it with refuses the folder, and the refusal names the library when
  that is another's folder. A folder taken out keeps its titles and is scanned no
  more, unless it lies inside the default folder (`insideDefault` of the
  folder): its files are the default folder's then, and the next scan makes the
  new ones titles of the first libraries.
- **A scan of the library** starts once it was given a folder: of its added
  folders and, of a first library, the default folder, where it takes the files
  of its kind ([Scanning](#scanning)). A file whose folder came
  to a library, or left one, while a scan ran is left to the next scan. Each
  folder says whether the last scan of it could reach it, and why not.
- **The folders and the layout**: a change of `library.layout` to `v2` is
  refused while a library has a folder outside the default folder
  (`LAYOUT_FOLDERS`). A change either way keeps the folders inside the default
  folder, at the same paths inside the other layout's; the files are moved by
  the library's migration, not by the change.
- **An original keeps its folder** (migration 065) once it is in the library's
  record, where nothing else says where it came from.
- **The operations** are an admin's: `libraries`, `library`, `createLibrary`,
  `updateLibrary`, `deleteLibrary`, `moveTitles`, `folderChoices`,
  `addLibraryFolder`, `removeLibraryFolder` and `Item.inLibrary` (the schema
  says what each refuses). None of them deletes a title or a file. A library is
  deleted only empty, or with `moveTitlesTo`, a library of its kind
  that its titles move to, all or nothing; its id is never given again. A
  first library's default folder goes to that library too, which keeps its own
  scan mode. The last library of a kind may go once it is empty, and the
  catalog makes another as above when it needs one. A change is logged with
  who made it. One the database gives up as a deadlock with another writer is
  tried three times, then refused (`CATALOG_BUSY`), nothing changed; so are
  `updateItem` and `deleteItem`.
- **A change can be held to what was shown**: a library's `fingerprint` changes
  with its name, its kind, its scans and its folders. `updateLibrary`,
  `deleteLibrary`, `moveTitles`, `addLibraryFolder` and `removeLibraryFolder`
  take it, and `deleteLibrary` also the `toFingerprint` of the library its
  titles move to and the `expectedTitles` it holds. Where one no longer fits,
  nothing changes (`LIBRARY_CHANGED`). `moveTitles` also takes what
  `titlesFingerprint(itemIds)` said of its titles, which changes once one of
  them is in another library or gone (`TITLES_CHANGED`). Each is optional;
  without it the change is made to what is there.
- **Whether a library can be deleted** is `Library.deletion(moveTitlesTo)`, with
  the sentence of the refusal where it can't. A library is never the one its
  own titles move to (`LIBRARY_ITSELF`, or `LIBRARY_NOT_EMPTY` while it holds
  any). An episode without its series is no title, and keeps a library from
  being deleted all the same; the sentence says so then.
- **The next episode of a moved series** in the default folder goes to that
  series: where the first shows library has none of the name, the scan takes
  the one in another shows library that has an episode from the default folder,
  of several the one made under that name, then the one made first. One whose
  year is known and more than one from the year the show's folder names is
  another show, and is not taken (one apart is the same: enrichment often gives
  a series the year next to its folder's); the first library's of another year
  is, where no moved one fits. An episode whose original the v2 layout took
  into the library counts by the folder that original keeps, also when that was
  taken out of its library since; where it is not known it counts as one, unless
  its library has an added folder.
- **What a scan could not take in** for an error is named in the log with the
  error, and counted in the scan job's `errorMessage`; its status is `done`
  all the same, and the next scan tries again. One line of the log a scan
  names the added folders it does not read, and why.
- **The scan mode** says when the catalog scans the library by itself: as its files change, on
  a schedule, or never ([Scans by themselves](#scans-by-themselves)).

## Storages

A storage is a mounted volume that keeps titles, with the layout `v2`: its own
`movies/`, `series/` and `.work/` ([The
library](https://github.com/zaentrum/zaentrum/blob/main/spec/catalog/library.md)).
The first is the volume `media`. A catalog that has no other notices nothing of
storages: no row, no file, no setting, and the paths it always had. One
function says where a title's folder, the arrivals and the work folder lie
(`library.PathsOf`, then `Of`, `OfTitle` or `Holding`), and
`internal/library/paths_rule_test.go` fails where another place joins them.

- **The operations** are `storages`, `addStorage`, `updateStorage`,
  `removeStorage` (admins) and `takePlace` (who hands files over), and on the
  command line `zae catalog storages`.
- **Its mark** is the file `.storage.json` at a storage's top, one JSON object:
  `platform`, the id of the catalog's platform (the setting
  `storages.platform`, made with the first mark), `storage`, the storage's own
  id, and `name`, its volume's name. All three have to be the expected ones:
  a storage whose mark is missing, can't be read or names another is away. It
  is written once, to another name first and then renamed, by `addStorage`;
  `media` gets its own with the second storage, after a folder of one of its
  titles was met there.
- **How a storage is** (`connected`, `nearly-full`, `full`, `away`) is asked of
  it every 15 seconds, with 10 seconds for the answer and one question open at a
  time (`storageops.Service.Watch`).
- **A storage may not answer at all**, as a network share whose server is off:
  every access waits, without an error. So every access to a title's file goes
  through `internal/storage/files.go`, whose functions are those of `os` and
  `path/filepath`, and exactly those with one storage. With several, an access
  is not begun while the storage is away, runs on a thread of its own, is waited
  for 10 seconds, and at most 16 threads wait for one storage. “Not there” is
  answered only where the mark was read after it, and a deletion, a move or a
  write is made only where the mark was read right before it; a folder that goes
  whole has it read once for the files of each folder in it. Everything else is
  an `Away`: “not known”, never “gone”.
  `TestL_C23_NoFileIsAskedForBesideTheStorages` fails where another place asks
  for a file. The health checks ask none. A deletion looks once more under the
  catalog's lock: a storage that goes away there keeps the lock for 20 seconds
  at most, and one that is away already for none.
- **What is given up on is still carried out** by the share, once its server is
  back. So a storage with a change that is out, a deletion, a move, a link, a
  folder, a file made or written, stays `away` until that has come back, also
  when it answers before; the log says why: “a deletion from before is still
  open”, or “a change from before is still open”. What is asked for again finds
  what the change left. Each instance of the service counts its own changes
  alone, in its memory: of one another instance, or another program, gave up on
  it knows nothing, and a restart forgets them.
- **While a storage is away**, nothing on it is marked as gone, retired, removed
  or cleaned, and what is owed to it stays owed; the others go on. A scan lists
  its arrivals as `folder-unavailable`. A removal, a replacement, a check and a
  hand-over there are refused with `STORAGE_AWAY`; leftovers name it under
  `unread`. The passes for chapters, picture areas and captions hand out none of
  its titles, and what failed there within the last hour counts as no failure.
  A volume that is taken out of `MEDIA_VOLUMES` or `LIBRARY_VOLUMES` is such a storage too.
- **No original of a further storage is retired**, by itself or by a list: the
  catalog has no setting yet that would allow it.
- **A worker** is given no title of a storage that is away. The record it is
  handed (`GET /api/analyze/items/{id}`) has under `library.storage` the `id`,
  `name`, `platform` and `root` of the title's storage, once there are several,
  so that it reads the mark itself before it writes. A worker whose storage goes
  away under a run reports the step as `pending` with the details
  `waits_for=storage-away`: that is no attempt, and the sweep sends the step
  again once the storage is back.
- **Where a title is kept**: what a scan or a hand-over makes of a file, on that
  file's storage; what is made by hand, on the one for new titles. Its new
  file, its extras and its packages lie there too: a file for it on another
  storage is refused (`STORAGE_OTHER`), and so is a link that leads to one. The
  refusal names the folder the file belongs in, by its path and then by its
  name: `Put the file into its folder “…”. Its name is “media:/…”.` A
  scan that meets the original of a title kept on another storage, where it is
  gone, lists it as `wrong-storage` with the folder it belongs in: it may be the
  only one, and is no `copy`.
- **A replacement whose storage goes away** in the middle leaves the title its
  file. The new one, in `.work/replace`, may have got its second name in the
  arrivals by then, or get it later: the answer names that path. With several
  storages a scan lists such a file as `replacing` and makes no title of it, and
  a hand-over of it is refused; the replacement asked for again takes it.
- **Room.** `takePlace` says where a file goes and promises the room it needs:
  three times its size, then twice once it was handed over, until the package
  is whole. What is free, less what is promised, less what is needed, may not
  be less than what the storage leaves free. A place is renewed by its id
  (`renew`), or by the same caller asking for as many bytes for the same: it
  stays one promise, and holds while its storage has the room. One that ran full
  answers `NO_ROOM`, and the promise is let go. A place nobody hands a file over
  to ends after 6 hours. The room is asked for again before a worker is given a
  title's folders: without room, or while the storage is away,
  the record is answered with 503 and `{"error", "reason"}`, `reason` being
  `no-room` or `storage-away`; the step waits, pending, without an attempt
  counted, and is sent again by the sweep, 10 minutes after its worker asked
  last. On each storage the oldest goes first: while it has no room, no younger
  one gets any, and a step that asks for the first time waits behind those that
  wait.

### Moving a title

An admin moves a movie, an episode or a series, with its episodes, to another
storage while it may be playing: `moveTitle`, `movePlan`, `storageMoves` and
`endMove`. `internal/moves` carries the moves out, one title at a time over all
instances.

- **What holds at any moment**: the title's folder is whole at one place, and the
  catalog names that place. Nothing of the old folder is touched before the
  catalog names the new one, and a file of it goes only once the same file was
  seen there. Where a catalog looks for a title, this one or an older one that is
  restored, lies all of it or nothing. The service may be stopped anywhere: the next
  one goes on.
- **The copy** lies in the new storage's `.work/moving/<id>/`. Each file's hash is
  worked out as it is read, compared with the one on record, and compared again
  with what is read back from the disk, past this machine's memory of it. A file
  has its final name only once it was read back. What a run before this one copied is
  read back once more, and counts where its hash is the one on record. That is
  `COPYING`; once all of it is there the move is `CHECKING`: it looks at what changed
  meanwhile, and switches.
- **Room** is asked for before the first file, and promised to the move until it is
  switched or ends. A move that waits for room is asked with the size that is known
  of it, before its folder is listed again; after a restart that is listed once more,
  as the title may have become smaller. A title that has room passes a bigger one that
  waits for it.
- **A storage that says it has room and refuses the write**, as a share with a limit
  does (`ENOSPC`, `EDQUOT`): it is remembered of the storage how much of the title it
  had taken. For 1, 5, 15 and then each time 60 minutes only a title that needs no more
  than that goes there, and what goes there comes off it; every other one waits
  (`NO_ROOM`), and nothing of it is listed. Then one title is tried. Once one came
  through that needs more, all go again. So no more than 27 copies a day are begun for
  nothing, however many titles wait, and once the storage takes writes again all of them
  move within the hour. An instance knows it for itself, and anew after a restart.
- **Other work comes first.** The move asks `library.Finished` whether anything is
  done with the title, or is to be, each ten seconds and once more under the title's
  lock. Where something is, the copy goes and the move waits (`WORK`, `ORIGINAL`);
  it begins anew by itself.
- **The switch** takes the title's lock, asks each folder of the title once more
  when it changed last, writes the paths (`store.RecordPaths`), renames the copy
  into its place, and ends the transaction. Work that begins meanwhile waits for it.
  Where the catalog's answer to that does not come, the row of the move is asked, and
  nothing is renamed back or deleted while it can't tell.
- **A move that is ended**, by an admin, by an order to another storage or with its
  title, is over at once. What its copy may have put at the title's new place goes
  into the trash of that storage; where that is away, the row stays with the state
  `over`, which nobody is shown, until it was asked. It goes only where it surely is a
  copy, which after an older backup of the catalog was restored it need not be: under
  the title's lock all that the catalog names in the title's folder is looked for on the
  storage it names, the record with the title's id, each whole version with its chain,
  each original with its size and quick hash, each subtitle; or the catalog has it that
  the title was removed. Else nothing is touched, the log says once which file is
  missing where, and it is looked at again after an hour. Of a title the catalog has no
  file of at all, a copy with a version in it stays.
- **The old folder** stays for 24 hours (`until`) and goes then, in the hours titles
  move in; after four already, at any hour, where a step waits for room on its storage,
  and later while that is away: only with both storages there, while no export reads it, and once
  every file of it is at the new place with its size and no older, or was removed
  since, and the catalog has none in it on record. It leaves its place in one step,
  under the title's lock, for that storage's `.work/trash/<day>/moved-<id>-…`, and
  is deleted there at once, each file after it was compared once more. What else came
  into it goes with its day of the trash. A folder that can't be told to be needless
  stays where it is, the log says why, and it is looked at again after an hour.
- **What waits, and why**: `WORK`, `ORIGINAL`, `NO_ROOM`, `STORAGE_AWAY`,
  `NOT_MOUNTED`, `HOURS`, `TURN` and `RETRY`. A title that is `DAMAGED` (a file's hash
  is not the one on record), whose file is gone or lies outside its folder
  (`FILE_GONE`), or whose folder holds a link or another thing that is no file
  (`NOT_A_FILE`), stays where it is until it is ordered again; `StorageMove.file` says
  which file it is, by its path in the title's folder.
- **What fails**, as a file that can't be read or a copy that can't be read back as it
  was written, waits for another try (`RETRY`), after 1, 5, 15 and 60 minutes. After
  the fifth failure one after another the title stays (`FAILED`) until it is ordered
  again, and `StorageMove.file` names the file, where the cause is one. The log has the
  cause each time it is another. An instance counts for itself,
  and anew after a restart, after a wait for anything else and after an order; a
  catalog that does not answer counts as no failure.
- **Portions**: no more than 8 MiB are written before they are on the disk, and less
  on a storage that needs longer than a second for them, so that nobody waits long
  behind the move, and a slow storage never counts as away for it.
- **Nobody is told**: no message on the bus. The log has a line when a move begins,
  is switched, is over, and when its title stays.
- **A title is found again** after an older backup of the catalog was restored, which
  names the storage it was on then. At the start, when a storage is there that was not
  all through the last search, an hour apart at least, and once a day within the hours
  titles move in, the folders titles lie in are listed on each connected storage: the 256
  below `movies/`, the 256 below `series/`, and each series' `episodes/`. Only a title that
  lies in one and that the catalog has on another connected storage is looked at closely.
  Where it is not there, it gets the storage where it is whole. After a minute the old
  folders and the moves have their turn, and the search goes on where it stopped; a restart
  begins it anew.
  - Whole is what plays: the record with the title's id, for each episode a file covers its
    own; each version with a package by its id and with its chain; the original of one
    without a package. An original that is there has the size and the quick hash on record.
    A link counts as nothing.
  - An original beside a package, a subtitle or a trailer that is not there does not keep the
    title from being found: the catalog names it still, and the log says which.
  - Of two storages it is the one whose record was written last. No file is touched, and a
    title that is whole nowhere stays as it is.
  - A move of it to the storage it was found on is over, and so is one that stays as its file
    was gone; one to another storage goes on from where the title is.
  - A title that changed meanwhile, or that others held, is looked for again after an hour.

### Finished titles

A storage's `finishedTo` names the storage its finished titles go to by themselves, `stay`
for none: `updateStorage`. A storage that passes its titles on is named by no other, names
none that does so itself, and gets no title moved to it (`STORAGE_PASSES_ON`). The other
storage may be away. Once it is taken out, whoever named it has `stay`.

- **One after the other.** Where no title that is ordered can go, the mover finds the next
  one, orders it and moves it, in the hours and at the rate of the others. An admin's order
  goes first, then a flow's, then these; `askedBy` is empty for them. At most 20 of them
  wait, 10 of those for room as the catalog knows their size; smaller ones go past them.
- **Which one**: the title whose whole version was finished longest ago, by its id where two
  are equal. A series' own folder goes right before the first of its episodes that does, and
  by itself where none is to go; the episodes one file covers go together. One query finds
  titles that may go, and `library.Finished` is asked of each before it is ordered. A title
  that isn't finished is asked again after 1 hour, then 2, 4 and each 6. One that doesn't
  fit while 10 wait for room is asked again the same way, up to 24 hours; after 50 of them in
  a row the storage rests for 5 minutes. A restart forgets that. One that can't be asked, as
  a third storage is away, holds up no other.
- **Not before the titles were looked for**: after a start nothing is ordered until the
  search above is through on both storages.
- **With nothing to go** the titles are left alone. After 5 minutes, and each 5 minutes from
  then on, the counters PostgreSQL keeps of what was written to seven tables are read
  (`store.GoingPrint`), and the titles are asked for again only where one is another; once an
  hour in any case, as some titles are finished by the time alone, and when one that wasn't
  finished is to be asked again.
- **A title that stays** is not ordered again by itself, until it gets a new version, an
  admin orders it, or `finishedTo` is set again, also to what it is: then also one that
  stayed on an order to another storage. A title that has had no whole version for a day is
  listed as one that stays (`FILE_GONE`). `endMove` of a move `finishedTo` had ordered has the
  title stay in the same way (`ENDED`).
- **A change** of `finishedTo` ends the moves it had ordered and that were not switched, the
  one under way with them; those an admin or a flow ordered go on. Where it names a storage,
  every move that waits to go to the storage it is set on ends too, whoever ordered it; one
  that runs is finished. What has moved stays where it is. The log has one line: who, from
  what, to what, how many titles are to go.
- **How many**: `Storage.toGo` are the titles that are still to go, those that aren't
  finished yet among them, `Storage.notMoved` those that stay; together they are all titles
  of the storage. `storageMoves(state: TO_GO)` lists the first, `STAYS` the second with why.
- **Before the change** `Storage.passPlan(to:)` says how many titles lie there, how much is
  on record of them, what is free on the other storage, and whether they fit. Where they
  don't it may be done all the same.

## Files by name

The catalog's records keep the full path of every file in this service's container.
Another service mounts the same volumes where it likes, so to it a file is named by its
volume and the path on it, `media:/movies/3f/…`: a volume's name, `:/`, and the path as it
is, byte for byte, with nothing escaped (`internal/names`, a copy of the rule in
zaentrum/schemas, `files/v1`).

- **Where the volumes are**: `MEDIA_VOLUMES`
  (`media=/var/lib/katalog,fast=/var/lib/katalog-volumes/fast`). Unset, it is `media` at
  `/var/lib/katalog` and what `LIBRARY_VOLUMES` names. No place may lie in another. With both
  set, each volume of `LIBRARY_VOLUMES` has to be in `MEDIA_VOLUMES` at the same place. The
  roots nobody sets lie on `media`.
- **An answer has names for who asks**: with the header `Zaentrum-File-Names: 1` every field
  that is a full path otherwise is a name, the sentences have names in them, and the answer
  carries the same header, on every route that answers JSON and on GraphQL. Without the header
  an answer is what it always was. The fields are listed in `internal/filenames/fields.go`; a
  test fails for a route or a field that is on no list. A call with a
  [key](#the-key-of-a-call) is answered full paths and no header, as its answer is kept for
  every further call of the key.
- **A report takes either form**, from everybody, without a header: `POST /api/ingest`,
  `POST /api/extras`, `replaceSource`, `addExtra`, and the workers' reports. What begins with
  `/` is a full path; anything else has to be a name, and becomes this service's full path
  before anything compares it. The records have the same bytes either way.
  A full path is one in this service's container, and there is no date on which
  that ends.
- **Who hands a file over** needs no mount at this service's place: `takePlace` answers
  `folderName` beside `folder`, the folder by its name, with or without the header, and `null`
  where the folder lies on no volume. Asked with the header, `folder` is that name too. A
  refusal that names the folder a file belongs in says its name as well, and says it once
  where the path was already answered as a name.

| Code | Status | |
| --- | --- | --- |
| `FILE_NAME` | 400 | what was said is neither a full path nor a name |
| `VOLUME_UNKNOWN` | 400; 503 to a worker's report | the volume is not mounted here; it says nothing of the title |
| `NO_VOLUME` | 500 | asked for names, the file lies on no volume that is mounted; the path is not said |

- **The places are kept** in `com_nalet_katalog_volumes`: at its start the service writes a line
  for each volume that has none. That of a volume that is mounted no more stays, as titles may
  lie there. A line that names another place than now, or one that another volume lies at, in or
  around, is put right, or deleted where its volume is not mounted, and the log says what it
  was. With a record that names a file at that place the service does not start instead, and says
  how many there are: mount the volume there again. The columns that count are in
  `internal/store/recordpaths.go`; a test fails for a column that may hold a path and is on no
  list. Where the table is missing or this role may not write it, the log says so, and the
  service starts.
- **A root outside every volume** (`SCANNER_NFS_ROOT`, `ARRIVALS_ROOT`, …) leaves its files
  without names: the service says so at its start, writes no line, and answers full paths to
  everybody. Give that place a volume in `MEDIA_VOLUMES`.
- **A worker that has not mounted a title's volume** reports the step as `pending` with the
  details `waits_for=not-mounted:<volume>`. That is no attempt and no failure: the sweep sends
  the step again 10 minutes after the worker was heard of last, as often as it takes, and an extra
  likewise. An extra that is encoded stays `transcoded` when its packager says so, or fails while
  the storage is away: its transcoder is sent a trigger then that is no retry, and announces it
  again.
- **A title whose file has no name**, as its name on the disk is no UTF-8, is not handed out by the
  claims of the pictures, the chapters and the captions to a worker that asks for names. Those
  behind it are, nothing is noted of it, and the log says its id once. A worker that does not ask
  is handed it with the full path.

## Collections

A collection is up to 500 movies and series that belong together, in an order
(migration 070). It has a name of 1 to 120 characters, which no other one has
whatever the case of its letters, a description of 2,000 characters at most or
none, a poster and a backdrop or none, and who made it: the catalog, of a
series of films, or an admin (`hand`). A title may be in several. A season, an
episode or a track is in none.

- **The operations** are GraphQL's, an admin's: `collections` (by name, by the
  number of titles or by when they changed; `search`, words the name holds; by
  who made them; 50 a page, 200 at most) and `collection`, `createCollection`,
  `updateCollection`, `addToCollection`, `removeFromCollection`,
  `moveInCollection`, `releaseCollection` and `deleteCollection`, and
  `Item.collections`, the collections a title is in.
- **The order** is the admin's: titles are added at the end, `moveInCollection`
  puts one at a place, 1 for the first, and a place past an end is that end.
  Adding what is in it already changes nothing about that title.
- **A title that is deleted**, or given another type than movie or series,
  leaves its collections; the collection stays, also when it is empty. No
  title and no file is deleted by anything here.
- **A collection the catalog made** becomes one made by hand at an admin's
  first change of its name, its description, its titles or their order;
  `releaseCollection` hands it back, and within a minute the catalog sets its
  films, its name, its description and its pictures anew. What changes nothing
  does not.
- **A collection of a series of films that an admin deletes** is not made again:
  the catalog keeps the series' id, when and by whom.
- **One read**: the titles of an answer, their number and its fingerprint are of
  one read of the collection; a title deleted from the catalog while the answer
  is made can be missing from the list.
- **Changed meanwhile**: two changes of one collection run one after the other.
  Every change takes the `Collection.fingerprint` the caller was shown, which
  is another once the name, the description, who made it or its titles or
  their order change; where it is another by now, nothing changes
  (`COLLECTION_CHANGED`). Without one nothing is compared.
- **Refused** with a code and a sentence: `NOT_FOUND`, `COLLECTION_NAME`,
  `COLLECTION_NAME_TAKEN`, `COLLECTION_DESCRIPTION`, `COLLECTION_TITLE_KIND`,
  `COLLECTION_LIMIT`, `COLLECTION_NO_SERIES`, `COLLECTION_CHANGED`,
  `BAD_CURSOR`, `CATALOG_BUSY`, and `UNAVAILABLE` for a change on a catalog
  without migration 070, which lists none.
- **Pictures**: `GET /api/artwork/collection/{collectionId}/poster` and
  `…/backdrop` (also under `/api/manage`), with a bearer token or a stream
  token, cached as a title's artwork; 404 without one. Whoever is no admin,
  and whoever is capped or limited to some libraries, is given those of a
  collection only when two or more of its titles may be served to them, and
  is answered for any other as for one there is not. The catalog gives those of
  the collections it makes; an admin can't choose one yet.

### Collections of series of films

TMDB says which series of films a film belongs to. Enrichment keeps its id with
the film's other ids, source `tmdb-collection`, a locked title's too, and the
catalog makes a collection of every series it holds two films of.

- **What is in it**: the films of the series, whatever library they are in, by
  year, those of one year by the day of their release, a film without a year
  last; the first 500. Two copies of a film are both in it and count as one
  film.
- **Its name, description and pictures** are TMDB's, in `TMDB_LANGUAGE`, a
  poster and a backdrop. They are read when it is made, when it is handed back
  and, at most once a day, when one of its films is enriched. What TMDB does not
  say stays as it is.
- **When**: as a film is enriched, and in a pass a minute, which one instance
  runs at a time and which finds a film deleted or given another type, a year
  corrected and a collection handed back. Fewer than two films left: the
  collection goes, and it is made again once there are two.
- **A film matched to another film** changes its series with its match, as no
  match is made without TMDB's answer ([Identify](#identify)). Where OMDb alone
  knows the film, it leaves, unless its IMDb id is the one of the film it was.
  A new match that finds nothing anywhere leaves the film in its series. A film
  [handed over](#a-file-a-scan-took-first) as another one than its file's name
  matched is in its series until it is looked up as that.
- **Films matched before** the catalog kept their series are asked for by that
  pass, 30 a minute at most, one request each: 10,000 films take about 5.6
  hours. What was asked is kept, so a restart goes on where it was. Each
  collection costs one request more and up to two pictures. Once a pass finds
  no film to ask about, the passes of the next five minutes do not look for one.
- **While TMDB does not answer** no film loses its series and no collection its
  name, description or pictures. A pass stops asking after three films in a row,
  and what did not come is asked for again after an hour. A film that is deleted
  or given another type leaves all the same, also without a key, and with it a
  collection of fewer than two films.
- **An admin's word stays**: one made by hand, by a change of it, is not touched
  and gets no second one beside it, and one that was deleted is not made again.
- **A name another collection has** already: none is made, and it is tried again
  every hour; one that is there keeps the name it has.
- **The record**: `collection` in a film's `metadata.json` names the series
  (`tmdbCollection`) and, while the film is in the collection of it, the
  collection's name and the film's place (`order`); null for a film of no
  series. Where a film left, its place can stay empty.

## Episode lists

Of each matched series the catalog keeps the episodes TMDB lists: of every
season of number 1 or more, each with its season, number, title and day
(migration 084). A listed episode is never an item: no view, count, collection
or export of the catalog shows one.

- **Read** when a series is matched, and each time it is read anew.
- **Read again** daily for a series that runs, every 30 days for one TMDB has
  as ended or cancelled, and once more where the series has an episode the list
  doesn't have. One instance reads one series after another, looking for what
  is due every few minutes; nothing but TMDB and the catalog is read. With
  `TMDB_REFRESH_INTERVAL` 0, or without a TMDB key, there is no such pass.
- **A read that fails** leaves the list and its day as they are and is tried
  again a day later. A list is replaced as a whole or not at all. A series that
  is given another match has the list of the new one, or none until it is read.

**Missing** is a listed episode whose day is past (from 00:00 UTC after it)
and that the series has neither in a file of its own nor in another episode's;
a file that is gone is there. A listed episode with a day to come, or none, is
not aired. Specials are left out. The number is unknown for a series that is
`NOT_MATCHED`, `MATCHED_TWICE` (another series has the match), `NOT_READ`,
`NO_LIST`, or whose `NUMBERS_DIFFER` (it has an episode the list doesn't have,
or one without a season or a number), the first of these that holds. Nothing
is stored as missing: the answer is worked out when it is asked for.

- `Item.gapCount` and `Item.episodeList` (state, when read, the episodes that
  are not there, the ids of those the list doesn't have), of a series.
- `episodeGaps`: every missing episode, by `AIRED` (the default, newest first)
  or `SERIES`, searched, of a library or a series, a page at a time, with how
  many series have no number.
- `titles` with view `SERIES`: `gaps` `SOME`, `NONE` or `UNKNOWN`, and `sort:
  GAPS`, the most first and the unknown last.
- `GET /api/manage/gaps.csv` (and `/gaps.csv`): the arguments of `episodeGaps`
  by their names (`search`, `library`, `series`, `sort`, `descending`), every
  episode they match: `series`, `season`, `episode`, `title`, `aired`,
  `library`, `series_id`. The file is `missing-episodes-<UTC time>.csv`.

## One file, several episodes

A file may hold more than one episode, a double-length finale, and it is
never split: there is no clean boundary to cut at. It is packaged once and
serves every episode it holds (migration 045, the library's published v2
model).

- **Its name** numbers them: `S05E15-E16`, `S05E15E16`, `S05E15-16`, also
  `.E16`, `_E16` or ` E16` after the first, and more than two
  (`S05E15-E17`, `S05E15E16E17`), letter case aside; the file covers every
  episode from the first to the last, ten at most. A number after a dash
  that a digit or a `p` follows is none (`S05E15-720p` is the fifteenth
  episode in 720p), nor is one that does not come after the one before it:
  the name then numbers the episodes before it. The token stands apart from
  the words around it, as a single episode's did.
- **Its holder** is the first episode it covers, the lowest number: the file
  is the holder's as any episode's file is its episode's, and its source,
  its versions, its package, its pipeline run and its retire are the
  holder's, in the holder's folder. The holder runs the pipeline as any
  episode does.
- **The other episodes it covers**, of the holder's series and season, are
  linked to it once the scan has walked every file (an episode's own file
  may be walked after the file that covers it): the catalog's episode of
  that number, or one the scan makes as it makes any episode (its scan step
  done, its discovered event sent, so that the enricher reads its title,
  overview and images). Each keeps an item of its own and names its holder
  (`coveredby`); it has no file of its own and runs nothing, its steps of a
  file (`tidb` to `package`) not applicable, saying whose file covers it
  ("covered by the file of episode <holder>, which runs the pipeline for
  every episode it holds"). An episode of that number with a file of its own
  is left alone, its own file wins, and one another file covers already
  stays that file's; the scan's report says so. An episode the file covered
  that its name numbers no more (the holder given another file) is unlinked,
  and so has no file. A file the scanner took in before it read its name's
  numbers (`S01E01E02` was none to it) gets them.
- **Acting on a covered episode acts on its holder**: `reencodeItem`, the
  re-encode queue, `packageItem` (`POST /api/items/{id}/package`) and the
  take-in (`POST /api/items/{id}/takein`) by its id each act on the holder,
  the answer the holder's and saying so; `replaceSource` of a covered
  episode is refused (`SOURCE_COVERED`, naming the holder), and of the holder
  too while its file covers others (`SOURCE_COVERS`: no replace of a file of
  several episodes is designed yet); the analyzer's reset of a series leaves
  a covered episode alone, as it does one without a file or whose file is a
  [disc image](#disc-images).
- **The library's records**: the worker record of the holder names the
  episodes its file covers in its `library.source` (`covers`: the holder
  first, then the others in episode order), which the packager writes in its
  source record; a file of one episode names none. The holder's
  `metadata.json` numbers it up to the last episode its file covers
  (`library.numbering.aired.episodeEnd`), and a covered episode's plays the
  holder's current version (`library.primaryVersionId`) and names it
  (`library.coveredBy`); a version taken marks the episodes the holder's file
  covers changed, so that their projections follow. The migration's adopt
  links the episodes its plan's sources cover (`db.sources[].covers`, the
  item first) in the item's transaction, refusing a plan whose covers the
  catalog cannot link, and a revert puts the links back as they were; the
  catalog's export names each item's `coveredBy`.
- **Removing** a covered episode touches no file (it has none), and its
  holder's file covers one episode fewer. Removing the holder keeps the
  episodes its file covered, unlinked, with no file now, and the answer
  names them (`unlinked`); removing their series takes them all.

The console reads an episode's `coveredBy` (the episode whose file covers
it) and `covers` (the others its file covers, in episode order).

## Disc images

A disc image (an `.iso` or `.img` file) is no file the library holds: it is
converted to a single file first, or stays out. The scanner passes over one,
making no title and no asset, and the scan job's `report` (GraphQL
`scanJobs { report { kind path itemId reason } }`, the first 1000 entries;
the log says every one) lists it as `unsupported`, "disc image: convert it to
a single file". A title whose file is one already (taken in before) is named
in the report, and runs nothing of it: its steps that read its file fail for
good with that reason (its transcode and package made failed when it has
none), which the processing overview lists among the failed steps; the
enrichment sends it no further, and it is not encoded again, queued, packaged
(409), taken in nor retried. `POST /api/ingest` refuses one (400), and
`replaceSource` gives no title one. Such a title is given a single file with
`replaceSource`, or removed.

The report lists, as `not-linked`, the episodes a file's name covers that
the scan left alone (see
[One file, several episodes](#one-file-several-episodes)), each with the
file and the episode.

## The library

With the setting `library.layout` at `v2` the share's root is the library:
`movies/`, `series/` and `people/` hold its record, written once, and
`.work/` everything else (the arrivals in `.work/incoming`, the extras taken
in by the API in `.work/extras`, the files handed to replaceSource in
`.work/replace`, the workers' handoffs, the trash, the migration's runs).
katalog-manager decides every path in it, by the path rules of
`internal/library/paths.go`, and hands the workers theirs in their worker
records (`library`, contract 1). With `legacy`, the default, nothing of it
is read or written: the service works as before.

**The work folder's folders.** With `v2` the service makes them at its start,
`ARRIVALS_ROOT` and `EXTRAS_ROOT` among them. A catalog that holds nothing
yet, no title, none it removed, no file and no package, gets all of them,
with the folders above them, and `movies/` in the library's root where none
of them lies in it. That is who makes them on a new, empty volume: the
transcoder and the packager make a store only where the folder above it holds
something. A catalog in use gets nothing made on a volume that is away, as
what is made in its empty mount point would pass for the volume:

- A folder is made below the library's root only where that is there and
  holds something, one level at a time, and the root itself is never made.
  `people/` alone does not count: a write into the empty mount point made
  it.
- A folder that `WORK_ROOT`, `ARRIVALS_ROOT` or `EXTRAS_ROOT` sets, outside
  the library's root or below it, may be a volume of its own, and is judged
  by itself: it is made only where the folder above it holds something, and
  nothing is made in it while it holds nothing. The other volumes' folders
  are made all the same, also while one does not answer.
- A volume mounted below the library's root that none of the three names is
  not told apart from a folder of the library's: set its variable, such as
  `WORK_ROOT` for one at `.work`.

What could not be made is said in the log, for each of these volumes by
itself, and the service starts and answers. Where the arrivals' volume is
away or does not answer, the default folder is shown as one that can't be
reached ([Scanning](#scanning)). The service looks again every 15 seconds and
makes the folders once the volume is back. So it does where the database did
not answer: nothing is made on a guess. Making them holds the start up for 10
seconds at most, also where the disk or the database does not answer.

**While the library is away.** A volume that is not mounted leaves its empty
mount point, and a folder made in it would pass for the library from then on.
In either layout katalog-manager makes a folder below the library's root only
while the library is there: its folder holds something, and, for a folder
under `movies/` or `series/`, something besides `people/`. It asks the disk
alone, so a library of any shape that holds something is written to. What is
refused waits, and nothing is noted as written or failed for it:

- A worker record that would record its title, a packaging report and an
  attached subtitle answer 503, and are asked again.
- A retirement that cannot write its event stays as it is, its retire step
  pending, and goes on at a later pass.
- The removal of a recorded extra is answered with an error, and is to be
  asked again.
- The projector does nothing while the library is not there
  (`library.layout`, below), and never makes a title's folder.

A new or emptied library of a catalog in use needs one folder made in it once,
which the log names: **`movies/`** in the library's root. A new catalog needs
no step. A mount point that holds folders already, as an earlier version
could leave them by writing into it, cannot be told from the library.

The library's settings are read on every use, as `extras.scan` is:

- `library.layout`: `legacy` (default) or `v2`, to which it does not change
  while a library has a folder outside the default folder (`LAYOUT_FOLDERS`,
  [Libraries](#libraries)). With `v2` the scanner walks
  the arrivals and knows an original it has seen by its size and quick hash
  (a copy of one is skipped, a moved one followed, a deleted one named, a
  superseded one and its copies left alone), and one the library keeps at a
  path by that path;
  ingest, replaceSource and addExtra take files from the arrivals alone; a
  title is recorded (`item.json`) once it is enriched; the transcode's end
  makes the version its package builds, and packaging-complete takes the v2
  payload of a version or an extra (a refused one's folder goes to
  `.work/legacy/<day>/refused/`); the projector writes `metadata.json` and
  `person.json` from the catalog, and nothing while the library is not there:
  its folder, `movies/` or `series/` cannot be read, or it holds neither
  `movies/` nor `series/` although titles are recorded in it (a volume that is
  not mounted leaves such a folder; in a new or emptied one, make `movies/`
  once). The layout does not change while a title's or an extra's transcode
  waits for its packager (`LAYOUT_BUSY`).
- `library.originals`: `keep` (default) or `delete-after-package`: the
  retire job's policy, which an admin's list of originals to retire leaves
  as it is (see
  [Retiring the originals of a list](#retiring-the-originals-of-a-list)).
- `library.retire.list` (`dry-run`): what an admin's list of originals to
  retire may do: `off` (none runs, and one that runs stops), `dry-run` (a
  list says what it would retire, and retires none) or `on` (a run retires
  the titles a dry run found it would; see
  [Retiring the originals of a list](#retiring-the-originals-of-a-list)).
- `library.retire.list.maxAge` (`24h`): how long a dry run's word on its
  titles holds for a run of them; above 0.
- `library.replace.clients` (none): the addons that may give a title another
  file with `replaceSource`, and have its old original go: the OIDC clients
  of their service accounts (a token's `azp`), separated by commas or spaces.
  An addon it does not name is refused (`FORBIDDEN`).
- `library.superseded.delay` (`7d`): how long the master of a superseded
  original has been complete at least before the retire job retires that
  original, counted from the master's completion, so that a wrong file given
  in its place can be taken back meanwhile; `0` none. The trash's grace
  follows as for any retired original.
- `library.superseded.accept`
  (`surround,maxAudioChannels,losslessAudio,objectAudio,dolbyVision,stereo3d`):
  what the retire job may give up of a superseded original against its
  title's master on its own — the deletion gate's names, by commas or spaces,
  or `none` —; `maxAudioChannels` only while the master keeps a stereo track,
  `dolbyVision` only while it keeps the HDR. It narrows what the master spec
  drops by design (the default, all of it: ADR-0015's decision 2 lists Dolby
  Vision, where the package keeps the HDR, among what is dropped, so a
  superseded original that gives up only that goes without an admin) and
  never widens it: a value with
  a name beyond that — another of the gate's (`subtitleLanguages:de`,
  `videoBitDepth`, …) or none of them (`surroud`) — is refused when it is
  set (`createSetting`, `updateSetting`), and one stored so accepts nothing,
  a problem of the settings logged at start and by the retire job when it
  changes. A loss of the spec's it leaves out holds the original for an
  admin; any other keeps it until a master carries it.
- `library.verify.new` (`on`): whether the verifier verifies each new
  version in full once (see below); `off` leaves new versions unverified
  until the retire job verifies one.
- `library.verify.again` (`0`, never): after how many days, `1` to `3650`,
  each title's files are read again and compared with their record (see
  [Files read again](#files-read-again)). Anything else is refused where it
  is set.
- `library.retire.delay` (`10m`), `library.retire.rate` (`30` a minute),
  `library.verify` (`full` or `chain`), `library.verify.maxAge` (`30d`),
  `library.superseded.grace` (`24h`), `library.trash.grace` (`24h`, from its
  move on; `0` deletes a retired original once its deletion is noted). A
  duration is a Go duration or days (`30d`).
- `library.reencode.rate`, `library.reencode.inflight`,
  `library.reencode.window`: how the sweep sends the re-encode queue (see
  [The re-encode queue](#the-re-encode-queue)), in either layout.
- `library.move.rate` (`40`) and `library.move.window` (empty: any time): how quickly, in MiB a
  second, and in which hours titles [move](#moving-a-title) to another storage. `0` is no limit,
  and a rate that can't be read counts as the default, 40. The hours are two times of day in the
  server's local time, `23:00-07:00`; with hours that can't be read no title moves.

A title's original lives in the library from its first version on, in that
version's folder: `versions/<versionId>/original.<ext>`, named by its
extension alone (lower-cased when it is 1 to 8 letters and digits, else
`bin`; `original-<n>.<ext>` for a version in parts), as the schemas' record
logic names it: nothing in the library says where a file came from. Until
then it waits where it arrived, in `.work/incoming`. The catalog keeps the
name it arrived under, and its place among the arrivals (its source's
`libraryPath`), only until its source's record is written, as
packaging-complete, a take-in and the adoption leave it: from then on the
source's name is the library's, and its original is known by where it lies.
katalog-manager decides
what the packager's run does with a title's source, in the worker record's
`library.build`: `mode` is `establish` while the source has no version (the
package and the original, renamed into the version's folder with it, under
`originalName`), `takein` while its step `takein` waits or runs (the original
alone, no package), `add` while the source's version holds its original alone
(the package is added to that folder, `versionDir`), and `repackage` once a
version of it is packaged (a new version, its package alone, the original
staying where it lies: an older version's folder, or where it arrived; the
worker record's `path` is where it lies). packaging-complete takes the
payload's `original: {path, name}` with the version, in one transaction: the
source and the asset of the title's file point at it there; a path outside
the version's folder, a name the library does not give one, one
`version.json` does not name, or a file that is not the source's is refused
(422). `takenIn: true` records a version with no package, `taken` (migration
044): the title plays from its original as one without a package does. A
refused folder goes out of the record only once the original a run renamed
into it is back where the catalog says it lies, and a version taken in keeps
its folder, its original and the subtitles attached to it, the package added
to it going out.

A run whose handover was lost (its version's folder placed, the original
renamed into it, nothing recorded) is taken again the same: the version
being built is kept until it is recorded, so the run taken again is handed
the same version, folder, mode and name for the original, and reports the
folder it finds there again with the same payload. Its workers are handed
the original where it lies (found in that unrecorded version's folder by the
source's size and quick hash), never the arrival it left; that version is
never made another file's (`replaceSource` waits, `SOURCE_BUSY`), no
title is taken in from where its original is not, and a removal that keeps
the files puts the original back where the catalog has it.

A title is taken in when it gets no package now and its source has no
version: its transcode was refused (the transcoder keeps the original of a
picture no package would show as it is, its error ending "kept the
original"; that transcode is retried no more), or its transcode or its
package failed with no attempt left. The service sends the packager its step
`takein` (`transcoded`, step `takein`) at once when the worker reports the
failure, and the sweep sends what that missed; the step is counted in the
processing overview, retried and reaped as any other, and holds the layout
(`LAYOUT_BUSY`). A take-in reported failed whose version was taken all the
same (the answer to its handover lost) is done, not sent again. `POST /api/items/{id}/takein` takes a title in by hand. A
package is added to the version later by `reencodeItem` or `packageItem`.

The retire job runs once a minute in the sweep, in one instance at a time.
With `delete-after-package` it deletes a title's original once a complete
version of it is as old as the delay, the title is not held, and every step
that reads the original is over: claimed (the step `retire` runs), the
original checked against its size and quick hash (and again right before
it is moved, on every path: a retirement resumed from its event,
a superseded original's), the version verified (in
full, unless a full verification — the migration's stage, the fill run of
its checksums or the verifier — is within `library.verify.maxAge`, when its
chain alone is checked;
an [attached subtitle](#attached-subtitles) in its `subs/` is no file of the
package the chain covers, and in full its bytes are held to its name),
its `original-deleted` event recorded with what the package does not carry
of it (an `original-deleted` event names the source whose original it
deletes, one event a source, as every writer of one does: one that names
none is not written), the original moved to `.work/trash/<day>/<sourceId>/` from its
version's folder (or from where it arrived, one from before), the files
that came with it from where it arrived, then the catalog says so: the
playback row is an original's, which points at its record, and the
sidecars' subtitle rows point at the package's renditions or the copies in
the record (found by their content), their ids kept. A mismatch fails the step with
the file's name and keeps the original. So does another title, an extra or a
subtitle that reaches the original, by whatever path, or of which that cannot be
told (as `deleteOldFile` asks it), before the event is recorded and once more as
the file goes, and so does a package that is not there by then, or a catalog whose
files are written all the while; a subtitle file beside it that another title reaches stays where it
is. An original kept once its event is recorded is what it was before: its
source present (or superseded) again, saying why, and its event taken back, so that the
record does not say that it was deleted.

No original is unlinked at its place, whatever `library.trash.grace` is. It is
renamed into its folder of the trash, each file into a folder of its own there,
`moving-<8 hex>/`, a name used once, where it stays; or, where the trash is on
another filesystem, into the same of `.<sourceId>.trash/` beside its place, which
the folder in the trash names (`.beside`) as long as that disk is away, and which no
scan reads, whichever the layout. Where the
original goes is noted in its source's row first, so that one found nowhere while
the trash is away is known to have left its place.
A call that moves a file may end long after it was made, the database having
ended its transaction meanwhile: so the same transaction is asked again once the
file lies there, and once more the one that notes the deletion. Where it ended, or
the title may not go any more, the original and what went with it are put back by
a hard link, over nothing, or, where the file gets none, by a rename that fails where
something is. Where another file lies at its place by then, or the
filesystem has neither, the original stays in the trash, its source `retiring` or
what it was, its row and the log saying where it lies and why, until a person takes
the other file away, or puts it back; for want of both the pass names it in
its error too. Only once `deleted` is committed is a file
unlinked, with a grace of `0`, or left to its grace. What a stop leaves, the next
pass tells by where the file lies:

| The job stopped | On the disk | In the catalog | The next pass |
|---|---|---|---|
| before the move | at its place | `retiring`, its event recorded | asks everything again, and goes on or calls it off |
| after the move, before its deletion is noted | in the trash | `retiring`, its event recorded | asks everything again, the file read where it lies: noted `deleted`, or put back |
| the same, the trash away or mounted empty since | nowhere | `retiring`, its event recorded | waits (`disk of …: not ready`), until the trash is there |
| once its deletion is noted | in the trash | `deleted` | the trash's grace, then purged |
| while it is put back | at its place, and in the trash (one file, two names) | `retiring` | the name in the trash goes, and as in the first row |
| its retirement called off by another instance, the move ending after | in the trash | `present`, `superseded` | put back |

An extra's original goes the same way; nothing claims it, so what a stop leaves of
it in the trash is put back, and it is looked at from the start.

| The original | A hard link | The rename that fails where something is |
|---|---|---|
| the service's own file | yes, where the share has them | on a local ext4, xfs or btrfs |
| another user's, the service may write it | the same | the same |
| another user's, the service may only read it | no: Linux, with `fs.protected_hardlinks` set (most distributions) | the same |
| any, on a network share mounted by NFS | as above | no: put back by hand |

What changes about the title counts until its deletion is noted, its event
recorded or not. Right before the move, under the title's lock, the job asks
once more whether the title is held, the policy deletes originals still (of a
retirement on its word: one an admin's list recorded goes on), the title's
pipeline reads the original again, and the version complete now is the one the
retirement went by; and whether the original and the version's folder (every
folder of it, its `package.json`, `version.json`, `checksums.sha256` and
`.complete`) are as they were before they were read, without reading them
again. A title for which one of these does not hold is called off: its event is
taken back, its retire step waits, saying why, and it is judged anew, by the
version complete then. A version is taken while its original is being retired,
as at any other time.

An original that is neither where it was nor in the trash is noted as deleted
only where it is certain that it is gone: its root and the last folder there is on
its way can be read and hold something, and no step of the title is at work. The
title's own folder may be empty, unless the catalog has another file in it; one
above it may not. A
share that is away, an empty mount point or a folder that can't be read tells
nothing: the retirement waits as it stands (`disk of …: not ready`) and is gone on
with once the share is there. After 24 hours without word it is called off: the
source is present again, saying why, and no title stays `retiring` for ever; what
of it lies in the trash is put back once that is there. One that was about to go into
the trash waits the same way while the folder made for its move is not there: a trash
that is not mounted may hold what another title's move made in its place. One noted as
deleted that was found nowhere has no folder of the trash in its row, and the purge
takes no original for it; its `error` (`LibrarySource.error`, `Extra.error`, and the
console's line under it) says `file: not in the trash when its deletion was noted`, and,
once a purge finds the file in the trash after all, where it lies. Nor is a share that hangs waited
for: a title has the larger of ten minutes and three times as long as what it
has to read takes at 50 MB/s, and then is left (`disk: no answer within …`),
its original where it is, for the next one; it is asked again ten minutes later,
once the share answered. The sweep waits for a pass a minute at most and goes on
beside it.

Where the packager makes 5.1 companions (the `surroundAudio` of the rules it
reported last names a codec), no original is retired before its
title's current package carries the surround it had: when the package's
essence (which counts its 5.1 companions) lacks the `surround` of the
original's, or holds fewer channels than a 5.1 of it would (a 7.1 original's
5.1 is enough, a 5.1 original's stereo is not), the original is kept, its
source saying why, and its retire step waits — failed, with no retry of its
own, its error "its package has no 5.1 of the source's surround; re-encode it
first", its details `held for version <versionId>, check <number>` — until
another version of the title is complete, an admin retries the step, or the
deletion check has another number (below: one an older check held is asked
again). The essences alone
decide: an original whose only surround tracks the packager makes no 5.1 of
(commentaries, audio descriptions) is kept too, though the compliance check
finds its package lacks nothing processing again would make. `{"held": true}` queues these titles to be encoded again
(see [The re-encode queue](#the-re-encode-queue)). A packager that makes
stereo alone (`surroundAudio` off or empty) makes no 5.1 of any title, so
then no original is kept for its surround: what it gives up is in what its
source lost (`surround`, `maxAudioChannels`), as a list's dry run says it. A
packager that reported no rules yet is taken to make 5.1 companions.

What a retirement may give up is what the master spec drops by design (the
platform's ADR-0015, decision 2), and nothing else: `surround` and
`maxAudioChannels` (the channels above the package's, while it keeps a stereo
track), `losslessAudio`, `objectAudio`, `dolbyVision` (while the package keeps
the HDR: its top video rendition HDR10, `PQ`, or `HLG` where the original's
base layer is HLG) and `stereo3d` — one list (`SpecDropped`), and a name
added to it is dropped on every path. Any other loss the gate names — a
language, a subtitle track, a forced or SDH subtitle, a style or a font,
closed captions, a lower bit depth or height, the HDR10 metadata, a
commentary or an audio description, and `interlaced` (the gate compares it
beside the validator's, which leaves it out, and the list doesn't name it) —
keeps the original until the title is packaged again. An original in fields
is not retired for now, whatever was done to make its package progressive:
reviews found originals whose package was called whole and wasn't, so no
word of a package's scan lets one go. In fields is read the widest way, of
its picture, its one video stream that is no cover (the record logic's
`attached_picture`, line for line: a stream the container marks as an
attached file - the attached picture flag, or both a `filename` and a
`mimetype` tag, an empty one present too; the flag marks it only as the
number 1 or `true` -, of a cover's codec, `mjpeg`,
`png` or `bmp`, always, its mimetype, where it has one, `image/*` (trimmed,
in any case; an empty one is none; an MP4's cover, which has no mimetype,
needs the flag), its tags read without case (two names that differ only by
it and disagree make it no cover), and with no length of its own: every
count of its frames it is given, `nb_frames` and every tag whose name
begins with `NUMBER_OF_FRAMES`, a count in digits alone of at most one (one
that is there and can't be read, `"1.0"`, `" 5"`, `"+1"`, `"1e3"`, a
boolean, makes it no cover), and no tag whose name begins with `duration`,
in any case; the duration ffprobe gives a stream from its file is no mark.
The record logic marks `attachedPic` on what this rule calls a cover and
nothing else, so a record's picture, its first video stream not marked
`attachedPic`, is its probe's film. A file's name decides nothing, and a picture track not so
marked, of another codec - a `webp` image among them - or with a length, is
a video stream): its
record or its stored probe lists more than one such ("its record lists 2
picture streams, so which is its picture can't be told"); its record's
picture (its first video stream not marked an attached picture) is not its
stored probe's film, the same stream by its index (its closed captions are
kept on it too: what the one says of the codec and the field order may be
another stream's); its record says
`interlaced`, or its picture a `fieldOrder` other than `progressive` (`tt`,
`bb`, `tb`, `bt`, `unknown`, …); its stored probe
(`sources/<id>/ffprobe.json`) gives its picture such a `field_order`, or
can't be read, or is no probe of a file (no object, no list of streams, a
format that is no object, or lists no picture, no video stream that is no
cover); the
`scan` of the package of the version it is retired from (read whatever that
version's `version.json` says; `versions/*/package.json`, the transcoder's
renditions contract the packager copies) is no object (`null` among them),
or `found` anything but exactly `progressive` (`fields`, `film`,
`telecine`, `mixed`, `field-pictures`, `unknown`, a word the gate doesn't
know, a blank, another type, none), or did something to the picture or
doesn't say (a `done` other than `progressive` or `none`, or none), or did
not verify it whole (`verified.ok` and `verified.complete` true, and its
read-through decoded every packet, or all but its leading pictures:
`packets` - `leading` ≤ `frames` ≤ `packets`, each a whole number from 0,
`leading` 16 at most; one without `leading`, from before that rule, is never
complete), or found
`progressive` and its own counts say otherwise (its read-through counted
chunks in fields, `verified.chunksInFields` above 0, or its examination,
`idet`, more `tff` and `bff` pictures together than `progressive` ones; a
count that can't be read holds too); the scan of the package of any other
version of the title, of it or of another source, doesn't let it go by the
same whole rule (every entry of `versions/` listed: one that can't be
listed, or an entry that is no folder of its own, a link or a file, holds
it; a version whose `version.json` can't be read or says no list of
`sourceIds` holds it); or such a version's package record can't be read
(one not there says nothing); its record's `interlaced` is anything but
`false` (missing, null, no boolean);
a read of its frames (see [Closed captions](#closed-captions)) found frames
coded as fields (`interlacedFrames`) or ones that repeat a field
(`repeatFrames`) in a window, or gave a count of them that can't be read; a
caption window its record keeps of its picture counted interlaced frames or
gives such a count; or its record's picture or its probe's film states no
field order, whatever any package's scan says: the field order is read as
written, exactly `progressive` on both sides, and a missing one is not
known ("its record's field order is not stated"). No word of
the transcoder's lets an original go, neither what its scan says was done
nor that it `found` `progressive`: a package called whole has been found not
to be, and the record is informational. What may let such an original go
later is an examination of the whole original itself, or a proof that its
package copies it; the catalog reads neither yet. A read of its frames that says nothing of interlaced or repeated frames
(an older analyzer's) leaves its fields not known, until it is read again.
`interlacedFrames` and `repeatFrames` see pictures CODED as fields (field
pictures, PAFF/MBAFF, MPEG-2 frames flagged interlaced), not pictures woven
into frames; only an examination of the pictures (idet) sees those. A reader
must not take the flag for the examination. What the scan says was `done`
(`inverse-telecine`, `progressive`, `deinterlaced-field`, …) is not read. An
original neither marked nor found to hold fields, with a field order
stated, goes the ordinary way. The hold says
why ("an original in fields is not retired for now: its record's field order
is tt").
So does an HDR picture (HDR10, with or without its
static metadata, HLG, Dolby Vision) whose package is SDR (`hdr`). The master
carries every track of its original: of a version made of one original,
every audio and subtitle stream needs a package track that says it was made
from it (`sourceStreamIndex`), whatever the other tracks are labelled — a
stream with none is lost (`audioTrack:2`, `subtitleTrack:5`), and its
language where no other stream of it is carried. A track's label is no
difference where it is its stream's own, the stream's was `und` (the catalog
learned it), or it is `zxx` or `mul`; any other — one language for another,
a language for `und` — loses the stream's language, and a subtitle no longer
for the hard of hearing, or forced, loses that. Where a stream has no track
that says it, and a package track says no stream, the records can't tell,
which keeps the original as any unknown does. A stream's language is
an admin's correction of it where the catalog records one for that stream of
the title's source with who set it (`setTrackLanguage`), set since the
original was recorded (one older was of the file the title had before), else
its label; the
retire job's report names an original it holds for a track labelled
otherwise than its stream, with both labels ("its audio track 1 (stream 2)
is en in its original and de in its package"), that an admin sees what to
correct. A package none of whose tracks of a kind says its stream (a record
written before they said them) is held by its tracks' languages counted: of
each language the original's streams against the package's tracks of the
kind (its stereo renditions; of its subtitles only one whose path, `subs/<n>`,
names the original's n-th subtitle stream of a kind it can be made of — a
picture of the same form, or text of a text stream an encode keeps, not
`mov_text`, which Matroska doesn't carry —: one made of a file beside the
original, which says so, `fromSidecar`, is numbered after the packaged
file's subtitles, or is named otherwise, `subs/legacy_0.vtt`, counts for
none), a language it has fewer of losing a track of it (`audioTrack:de`,
said with how many each has), and where a track it has more of could be one
of them under a label it may take, the records can't tell. A version made of
several originals keeps them (a track says its stream, not of which
original); a superseded original is held against its master, made of
another file, by the essences and its tracks counted so. Such
an original is held: the retire job holds it before it claims it, its retire step
failed saying "not in the package: …; kept until: the title is packaged
again", its details `held for version <versionId>, check <number>`, looked at
again once another version is complete (the re-encode
queue's `held` takes only those held for their surround), and a list's dry
run skips it, saying the same. What a package can't show keeps it too, until
it is known: an original whose chapters the catalog lacks (the view
`com_nalet_katalog_chaptersmissing`), or whose picture area is not measured
on the original itself (a package's keyframes can't tell a letterbox from
picture), is not due — each pass names it kept, with the reason, the first
100 of them ("N originals kept until their chapters and picture area are
known", said once until that changes, each by its id in the log) — and a
list skips it ("the catalog lacks its chapters: …", "its picture area is not
measured on its original: …"); a catalog without migrations 054 and 055
retires none.

Closed captions (EIA/CEA-608/708) ride in a video stream itself, an A53
cc_data SEI with each picture, so a source record's `closedCaptions` (of a
probe that decodes no frame) can't tell them, and a read of a few windows of
a package can show that it has captions, never that it has all of them. So
an original that carries closed captions, or whose captions are not known,
is not retired, whatever its package carries, a copy's too: the gate asks
the original alone, of what a read of its frames found (see [Closed
captions](#closed-captions)). One a window of whose read shows captions,
one with a stream of closed captions of its own (an EIA-608 stream, or one
tagged `c608` or `c708`, in its record or its stored probe, or as the read
found them, `captionStreams`), or whose record says it has them (its
essence's `closedCaptions`, its picture's `closedCaptions`, its stored
probe's `closed_captions` of its picture, 1 or true, a probe or a record
that marks its picture as captions (the disposition `captions`; a
`captionSignature` that is no boolean, of any codec, leaves them not known),
or a read
of every
packet of its picture that found a caption signature, `captionSignature`
true, or a scan of every packet, its record's or its read's, that found
captions), is kept for good ("its
original carries closed captions at start, 10%; an original that carries
closed captions is not retired"). The captions of a picture of a codec
whose captions a read of windows may not see (`hevc`, its suffix SEI) are
known as none only where its record says a read of every packet of its
picture found no caption signature (`captionSignature` false), or where a
scan of every packet that the contract's check takes found none; without
either, it is kept ("its closed captions can't be told by windows alone"), whatever
its windows found, and so is a picture whose codec neither its record nor
its stored probe states (it may be one of them). A read lets go of such a
hold, by its scan or once a record written again carries the signature. One whose captions can't be told is kept until a read
tells, failing closed: no read, a read of another file than the one at its
place now (its size and quick hash), a failed read, a window that decoded
no frame, a window the read reports that is no window (a value of another
type, one out of its range, an entry that is no object: a failed window,
never left out), an essence's `closedCaptions` that is no boolean, a
record that says no length (`container.durationMs` none, a string, 0),
more than one picture stream (a read reads one), a read whose length lies more than 2 s, or 1 % of it, whichever is
more, from its record's (`container.durationMs`), one whose window lies off
its place (the plan's, of the span its records give: within the greater of
10 s and its `gop` and 0.5 s of it; up to 30 s before it at the keyframe at
or before it, `keyframeBefore`; of a `gop` of 0 or none, within a frame
step and half a second) or decoded
fewer than 24 frames, a read whose
windows don't lie in the order of the video (each after
the one before it, none on another: a read that landed elsewhere, as on a
clock that starts again, reads the same frames over; one whose windows
overlap because its picture is too short for them to lie apart, of its
span, is said as that: "windows overlap: the video is too short for
five"), and a read without every planned window (the start and 10 to 90 %
of its picture's span, or as many as the span allows: one of five windows
and none at the start is not complete). Only an original a read of every
planned window found no captions in goes on them.

A record the gate reads holds the original where it says a thing twice (an
object of it gives a key twice: which one a reader takes is its choice),
where it lists no streams of its file (none, null, an empty list), and
where its essence doesn't state a fact the gate compares (`surround`,
`maxAudioChannels`, `videoBitDepth`, `subtitleLanguages`, …: a fact it
doesn't state is no "nothing to lose"), or states one as no value of its
kind as the record logic writes it (a flag a boolean, a count a whole
number, a language list a list of languages; null is a picture's height
or bit depth of a file with no picture alone, which the record logic
writes as null; of a file with a picture it says they couldn't be
measured); so does a package flag that is no boolean. The copy rule: an
original whose package copies its picture (its top video rendition's
`encoder` `copy`) is kept, as no record proves the copy carries it whole,
and so is one whose package states no encoder of its top video rendition,
lists none, or states a word that is none of the transcoder's encoders
(`hevc_nvenc`, `h264_nvenc`, `libx265`, `libx264`: "stream copy",
"passthrough", "remux" are none of them). A
superseded version made of an original that is still there (present,
retiring or superseded) is not removed: its package's scan is what the gate
reads of that original's fields. A superseded original's retirement asks
the gate again right before its event is written, after its master is
verified. A read that found nothing is held to the record it was made
under: once the record is written again, the gate takes it no more until
the original is read again; one that found captions or frames in fields is
of the file, whichever record. An extra's original the gate lets go is
checked against its record again right before it is moved.

**The contract's deletion check** runs beside the gate's own rules, and the gate
keeps whatever it keeps. It is the schemas' record logic (its
`tools/libv2_records.py`, the block "the deletion gate, shared", which the
validator and the rebuild run as the same text), record logic 20, ported
function for function under the same names (`internal/library/contract*.go`;
`contract.go` says which file holds what). Its one answer is `VersionGate`:
why the originals of a version stay, by key, or nothing. It computes what an
original and its package carry from their own records, and believes neither
record's word for it. So an original goes only where, among the rest,

- a scan of every packet of its picture found no closed captions: of the scan
  form 5, which lists where every stream starts (`starts`: `index`, `at`,
  `priming`) and the lines of every subtitle (`subtitles`), of that very file
  by its size, its `qh1` and its `sha256`, ending where the file ends, beside a read of the plan's windows that names the
  file and counted no fields. No scan, one cut short, of another form or of
  another file: the original stays. A Matroska picture whose own tag ends it
  before its sound is held to that end only beside such a scan; the catalog's
  own rule of reads (above) holds a read to the file's length still, and so
  keeps every one that ends more than a frame and half a second early;
- a package's `scan` proves every frame of that very file whole, its
  read-through of the same `sha256` as the scan;
- the stored probe is one of ffprobe 7.1 or later that lists every stream,
  and the source record says what the probe says, stream by stream;
- the package is as long as the original, and so are its picture and each
  sound, to a frame and half a second;
- each sound of the package starts where it does in the original, against the
  picture, to 50 ms, whether the samples its codec put in front of it count or
  not (`soundStart`: both readings, by every scan there is); its top video
  rendition has the pictures the read-through counted, two fewer or more at
  most (`pictures`); and each subtitle, and the script of a styled one, has no
  fewer lines than the scan counted and at most two of them, or 2 %, without
  text (`subtitleCues:<index>`). A number the package or the scan doesn't give
  is one not known: a package made before the packager wrote them keeps its
  original until it is made again;
- every sound, subtitle, attachment and data stream has its rendition by its
  stream's index, every chapter its mark, and the picture its rate
  (`frameRate`: of one whose rate varies, the faster of the two its probe
  states), its range, its width, its shape, its
  height and its colour detail beyond 4:2:0 (`chroma`), none of it only
  assumed;
- nothing of the picture is left unsaid that would be lost: HDR10 and HDR10+
  metadata, Dolby Vision, a second view, alpha, a crop or other side data
  nobody listed, a second programme;
- the package stands: it is complete, its checksums are its own, it says which
  originals it was made of, and its picture was encoded, not copied.

A record of an older worker, a field nobody knows, a scan of a form to come,
a value that is missing, null or of another type: kept. Where the record
logic would raise, the port keeps the original for its captions and its
fields both. No one accepts a loss of the captions, the fields, the package,
the records, the length, the start of a sound, the number of pictures, a copied
picture or unnamed sources (`NeverAccepted`); the other keys are losses the master spec drops by design
or keeps, as above — lossless sound only where the record says that it is,
not where nobody can tell what a sound is. A title's master made of another
original is asked what no version stands for (`ContractAlone`) and what the
master has less of (`contractAgainstMaster`: its pictures may be more than the
original's, not fewer, and it has to say where its picture and its sounds
start, which the other original's own times don't tell); and while the folder of the
version made of the original is still there, that version's own check has to
let it go too, since the original's `original-deleted` event names it.

An original held only because a package doesn't say numbers of its own (`startMs`, `pictures`,
`cues`) is asked again, by the next pass, once a package of its title changes (its `.complete`,
which holds the hash of its `package.json`): once the packager fills them into a finished package
no one needs to retry it. A hold for anything else, or for more besides, is left as it is. A
superseded original whose own version, still there, lacks them is held, saying why, and asked again
the same way; one an admin accepted is not held, and is looked at again every hour. A scan of every
packet of an original whose gate needs such a number is asked for once it is there, looked at once
a day.

A verdict counts for the number of the check that gave it alone. A hold an
older check wrote is looked at again (its details name no number, or another
one), a superseded original's by `supersededholdcheck` (migration 074), and a
list's review of a dry run an older check made is none (its digest begins
with the number). An original whose event an older check recorded, its file
still there, is asked again before it goes: kept, its event taken back, where
the check keeps it now or would accept other losses than the event names. An
event accepts every loss the check names and no other, as the validator asks.

Right before the file goes — the original of a version, a superseded one, one
resumed from its event — the disk is asked (`contractDeletionProblems`,
`internal/library/contract_disk.go`; the record logic's `deletion_problems`):

1. the original, read whole once more, has the `sha256` its scan read;
2. the version's folder is no link and holds none;
3. `package.json` is the record the check was asked with, and stands;
4. every file its checksums list is there with its bytes;
5. they list every file `package.json` names, and every playlist is whole: its
   beginning and end, a duration for each segment, each of its files a whole
   part of a movie, as many segments as the record says, their durations
   together the length it says, within half a second and half a millisecond a
   segment (a length that is missing, unreadable, 0 or below keeps the
   original);
6. the file to delete is none of the package's own;
7. what can't be read is a problem.

One rule is the catalog's own, and stricter: an original the version keeps in
its folder and its checksums list stays, where the contract lets it go: the
catalog takes a version's record and its package's files alone for what its
checksums may list. Then the
file at the path has to be the very one that was read, by its device, its
inode, its size and its times, the time of its last change among them. The log
says what was wrong; the source's row says "original on the disk: not the file
that was read" or "package on the disk: not whole".

What the console and the command line show of a loss is in words
(`LossWords`, `internal/library/gate_words.go`): "audio track 2", "picture
metadata"; the contract's own reasons go to the service's log, once for an
original and again when the check's answer changes ("the deletion check of
original … names, against version …").

Tests hold the port to the record logic, which is vendored with its schemas,
its validator and its example library in `internal/library/testdata/contract`,
every file by its sha256 (`SHA256SUMS`, itself pinned):

- `TestThePortIsTheContracts`: the vendored record logic has the port's number,
  its scan the port's form, its lists the port's words. A record logic of
  another number fails here until the port follows it;
- `TestThePortAnswersTheContractsOwnVectors` and
  `TestThePortAnswersTheContractsDiskVectors`: every question the schemas' own
  tests ask of the check, and of the disk, with the record logic's answer;
- `TestThePortAnswersAsTheContract`: the titles of those questions with every
  place of every record changed, one at a time and two at a time, and 30,000
  titles made of them with several scans of forms 0 to 7, several renditions,
  and numbers at the edges, missing, null, negative, text and huge
  (`KATALOG_TEST_GATE_CHANGES` takes other counts);
- `TestEveryConditionOfTheCheckKeepsByItsName`: each condition alone;
- `TestThePackagesOwnNumbersAreHeldToItsOriginal`: where a sound starts, the
  pictures and the lines, at either side of what each may be off;
- `TestADeletionByAScanOfTheFormBeforeIsNoted`: what the validator says of a
  deletion of before 2027-01-01 by a scan of form 4 (a note), and of a later
  one (an error);
- `TestNoPackageShorterThanItsOriginalLetsItGo`: the lengths, half as long, at
  either side of the tolerance, not said by the package or by the original, and
  a probe that is short itself;
- `TestTheGateHoldsWhatTheRecordLogicHolds` (`internal/captions`): the whole
  gate, over inputs a generator makes at every edge the contract draws, of
  pictures at 25 rates and starts. It lets go nothing the record logic keeps.

The questions of the check want the same keys with the same reasons, word for
word, and those of the disk a problem wherever the record logic finds one; where
the record logic raises, the port's hold of both keys; and one difference: a
time of a probe written with `_` between its digits, or in the digits of
another script, which no probe writes and Python's `float()` reads, is none to
the port, and keeps the original. They need `python3`.

To follow a later record logic: run `testdata/contract/vendor.py <a checkout of
the schemas>`, which copies the files, asks the schemas' tests for their
questions again and writes `SHA256SUMS`; pin its sha256
(`contractSumsSHA256`) and the record logic's (`recordLogicSHA256` of
`internal/captions/differential_test.go`); bring each function that changed to the one of its
name; and raise `RecordLogic`, and `ScanForm` with the scan's form.

The check's arithmetic rounds as Python's does: a product is rounded before it
is added (`float64(a*b) + c`), as the compiler may otherwise fuse the two into
one multiply-add, which rounds once (arm64 does; amd64 built for x86-64-v3
does from Go 1.25 on), and a window at the edge of its slack would lie on the
other side. Every original-deleted event a retirement writes carries the read
the gate decided on (`captionsRead`: its windows as the record logic keeps
them, its span, its gop, the file it names, its scan, the release of the
ffprobe that read it, when it was read), as the validator judges a deletion by
the reads events carry; a test runs the schemas' validator on a library a
retirement wrote in (it needs `python3` with `jsonschema` and `referencing`).

A source record the contract's validator takes for none keeps its original
("its source record is none the contract takes: ..."): one its schema
(`library/v2/source.schema.json`, vendored beside it) refuses, or whose
`sourceId` doesn't name its folder. The gate reads the vendored schema with
`github.com/santhosh-tekuri/jsonschema/v6` (draft 2020-12, its formats
asserted) as the validator reads it: a number Python's json reads as no int
(`7.0`, `1e2`), or whose int is past 64 bits, is no integer; a date-time is
one Go's RFC 3339 reading takes; a pattern matches no string Python's
`re.search` doesn't (Go's `$` is the end alone; the two patterns that look
ahead are read as they say, of a string of one line). The validator's own
rules beside its schema apply too: a text under an id-like key (`name`,
`file`, `language`, `type`, `kind`, `sha256` and the others) with a line
break anywhere, or under any key but the six free-text ones ending in one,
and a key with space about it (Python's `str.strip`, which takes U+001C to
U+001F too), keep it for none. A record, a probe or a read whose bytes are
no UTF-8, or that gives a key twice in one object, the empty key `""` too,
can't be read (the record logic's port reads none of such a read either),
and a read's window may start at any second, before 0 too, as the schema
allows.

The gate takes a source record, its stored probe and a package only in the
forms the platform's writers write them (`internal/library/written.go`):
all three are the record logic's `json_bytes`, `json.dumps(doc, indent=2,
ensure_ascii=False)` in UTF-8, which the packager vendors and the schemas'
tools share (the probe is ffprobe's output loaded and dumped so), and
katalog-manager writes none of them. A text is as Python's encoder writes
it (its quote, backslash and control characters escaped, nothing else); a
whole number is in plain digits within 64 bits, never `-0`; a float is as
Python's `repr` writes it (`1e-05` and `1e+16` are its only exponents); no
key has space about it. Any other form holds, with the reason ("it is in no
form the platform's writers write: ..."): a form nobody writes is not worth
reading. That is a hold, no failure of the pass (its bytes no UTF-8, a key
given twice and a number no reader holds among them, and a package the
validator's own rules refuse); a record that is no JSON at all can't be
read, a failure as ever. A reading of the gate that fails anyway (a panic, its own or a
library's) keeps the original, says so ("the gate failed reading its
records ..."), and is logged; the pass goes on. A second test
(`TestTheRecordCheckTakesNoSourceRecordTheValidatorRefuses`,
`internal/library`) holds the gate's reading of a source record to the
validator itself, record by record: some 33,000 source records a generator
makes (`testdata/sdiff/sdiff.py`, pinned, with a floor), and any the gate
takes that the validator refuses fails it; it needs `python3` with
`jsonschema` and `referencing`.

The closing rule: the reads were made for, and tested with, some ways
closed captions and fields are carried, and the gate takes a read of no
other. An original whose record or stored probe has a container, a stream,
a film's codec or a picture off the closed lists, or more than one film,
or whose read names what is off them (`offList`), or whose source record's
own `offList` names something (one that is no list of names is
`offList:unreadable`; it is held beside what the record's streams show, and
what either says is off holds), has its closed captions
and fields not known, whether its captions are read or not, and is kept,
saying which by the analyzer's names ("closed captions and fields not
known: off the closed lists: codec:vc1"). So is one whose record marks a
stream `attachedPic` that the cover rule, with its stored probe's tags,
calls no cover, or leaves a cover unmarked: which stream is its picture
can't be told. The lists are the analyzer's (its
README, "The closed lists", and `pipelines/captions.py`), by the same names,
and the deletion waves' check holds the same; they are in one place here
(`internal/library/closing.go`), and a name added to one side is added to
the others in the same release:

- containers (ffprobe's `format_name`, a record's `container.format`):
  `matroska,webm`, `mov,mp4,m4a,3gp,3g2,mj2`, `mpegts`, `mpeg`, `avi`;
- video codecs (the film's `codec_name`), those whose decoders in ffprobe
  7.1 export the captions a picture carries: `h264`, `hevc`, `mpeg1video`,
  `mpeg2video`, `av1`;
- streams of captions of their own, of any kind: codec `eia_608`, tags
  `c608`, `c708` (the original carries them);
- video streams: one film; attached pictures (above) are passed over
  (`video-streams:<n>` for more than one);
- audio and attachment streams: any;
- subtitle streams: `subrip`, `srt`, `ass`, `ssa`, `webvtt`, `mov_text`,
  `text`, `microdvd`, `hdmv_pgs_subtitle`, `dvd_subtitle`, `dvb_subtitle`,
  `dvb_teletext`;
- data streams: codecs `scte_35`, `timed_id3`, `epg`, and tag `tmcd` (an
  MP4's timecode track, of no codec ffprobe names; a record's data stream
  is told by its probe's stream of the same index);
- a film of 486, 512 or 608 lines keeps an analog capture's blanking lines,
  line 21's captions among them, in its picture: off the list
  (`picture:vbi-lines`).

A record or a probe that says nothing of an axis (no container, no codec)
has nothing off it there: the analyzer's read lists the file itself, and
says what is off the lists. A source record that is no record of a file
(no essence object, streams that are no list of objects) can't be read,
and keeps its original, as a gate asked of no original lets nothing go.

The retire job holds one not known, its report
naming it ("originals kept until their closed captions are read"), a list
skips it, a superseded one waits, and a read of that original lets the
hold go; a hold the job would write once a read has landed is not written
(it reads them again under the title's lock).

What the records leave unknown is no loss to accept. The gate reads a fact an
essence lacks as nothing (of the original: nothing to lose; of the package:
nothing kept), and it reads the package's essence alone, which its writer
derives from the subtitles its record lists. So an original is held as for
its surround — before it is claimed, its retire step failed saying why, its
details `held for version <versionId>, check <number>`, looked at again once
another version is complete — when its record lists no stream and its essence says nothing of
its subtitles (it was never probed), or lists subtitle streams its essence
says nothing of; and, for an original with subtitles (its essence says it has
some, or its record lists a subtitle stream), when its package's
`package.json` lists no subtitles at all (no `subtitles` array: "its
package's record says nothing about its subtitles"), whatever its essence
claims; when the package's essence claims of what the original has more than
the subtitles its record lists, of those whose files are in the version's
folder, back (more tracks or commentaries, a language, a picture or a styled
subtitle, a forced or an SDH language none of them is); or when it lists some
and its essence lacks a subtitle fact the original has (`subtitleLanguages`,
`imageSubtitles`, …). A package whose record lists none (`"subtitles": []`)
and whose essence claims none of them carries none: the gate names what the
original loses of them (`subtitleTracks`, `subtitleLanguages:de`, …), which
keeps it as any loss beyond the spec does.

The same job retires an original another file took the place of as its
title's (superseded, by `replaceSource` with `deleteOldFile`) once the
title's master no longer needs it, whatever `library.originals` says — it is
the replace's word that has it go —, and as it retires an original
otherwise. Its **master** is the title's complete version made of the latest
file that took its place — the chain of files the title was given one after
the other followed (`supersededby`, 64 at most) — and not of it: while the
latest file has no complete version (given without a re-encode, or its
re-encode failed, and then given another), nothing it took the place of is
retired, whatever complete version the title has. It is due once its master
has been complete for `library.superseded.delay` (a week), while the title
does not hold its originals and no step that reads an original runs.

What deleting it gives up is the deletion gate of the master's package for
its record. It is retired on its own only while every loss is what the master
spec drops by design (as above) and lies within `library.superseded.accept`,
which narrows that and never widens it — by default all of it:
`maxAudioChannels` (while the master keeps a stereo track), `surround`,
`losslessAudio`, `objectAudio`, `dolbyVision` (while the master keeps the HDR)
and `stereo3d`; a name beyond the spec in the setting is a problem of the
settings, and left out. A loss of the spec's that the setting leaves out
holds it for an admin: superseded still, its row saying what it gives up,
against which master, and what of that the setting does not name
(`supersededHold`, migration 057), looked at again once another version is
its master, or another deletion check is in place (a hold for numbers a
package doesn't say, also once a package changes). `supersededOriginals(held: true)` lists them (a title's
`library.sources` say the same), and `decideSupersededOriginal(sourceId,
decision)` decides one: `ACCEPT` has the job retire it at its next turn,
giving up what its hold names, `KEEP` keeps it, never retired by the job. A
loss beyond the spec — a language, a subtitle, Dolby Vision of a master that
keeps no HDR, the channels of one that keeps no stereo — and an original
whose record does not tell what it carries keep it whatever an admin says
(its hold "kept: …", naming what keeps it: a language's tracks with how many
each file has, as "audioTrack:de (its original has 2 audio tracks in de, and
its package 1)"), until a master carries it; each pass that holds one names
it in its report, with that reason ("superseded originals kept for want of a
record" of one with no record). A replace that asks for the old file to go
says it is kept until a version made of the new file carries everything of
it the spec keeps, and asked about again by its key (`replaceSourceDone`)
says what keeps it ("the old file is kept: …"). Where the records leave
unknown what the master carries of the original's subtitles (as the retire
job tells it, above), neither the setting nor an admin accepts anything: its
retirement fails, its row saying why, and it is looked at again an hour
later.

Then it is claimed under the title's lock, its chain read again; checked to
be the file recorded (its size and quick hash), where the catalog says,
under a root the job deletes under or in its version's folder, no title's
file any more, its record verifying when it has one; the master verified as
a version is before an original goes; its `original-deleted` event recorded
when it has a record — naming the version made of it and accepting what of
the gate against the master that version's package lacks too, its reason
the master that took its place, all it gives up against it, and on whose
word (the setting's, an admin's too) —, else its row recording its deletion
(an original replaced before any version was made of it has no record);
moved into the trash alone, the subtitle files beside it staying the
title's where they are; its source `deleted`, by the retire job, the title's
retire step left alone. Called off before its deletion is noted — the title
held, its pipeline reading an original again, its master changed meanwhile,
the rules no longer letting it go —, its event taken back where it is
recorded, or failed before its event, it is superseded again, never present,
its source saying why, and looked at again an hour later (one the rules
hold, at its next turn); one a stop left in the trash is asked again by the next
pass, and finished or put back, and one there without an event is put back. Each counts against
`library.retire.rate`. The version made of it, superseded, is removed after
its grace once its folder holds no original, and versions whose folders
hold one take no other's turn of that.

A superseded original's life, then: superseded by the replace, where it
lies (the arrivals, or its version's folder); kept while the latest file has
no complete version, then for `library.superseded.delay` after that version
completed; held for an admin when it gives up more than
`library.superseded.accept` leaves to it, until an admin accepts or keeps it,
and kept, whatever an admin says, when it gives up more than the master spec
drops, until a master carries it; then
claimed, checked, its master verified, its event recorded, moved into the
trash, `deleted`; gone from the trash after `library.trash.grace`.

The same job deletes an extra's original only where the deletion gate lets
it go, as a title's: an extra's folder holds no record of its original (no
essence, no streams), so the gate can't tell what deleting it gives up and
keeps every one, whatever `library.trash.grace` is; the pass names them
("N extras' originals kept: no record the deletion gate can read"), and
`captionReads.extrasGated` says the step goes through the gate (a rule that
reads a record of an extra's original lets those go, once its folder is
recorded and verifies, and nothing else of the catalog reaches the file). It
removes a superseded version after its grace (`version-removed`, its folder
deleted) once its
folder holds no original (one there is retired first, against the newest
package of its source), no original in its trash's grace (`.<sourceId>.trash/`, purged
first) and no file its checksums do not list (such a one keeps the
folder, said in the log; a version without checksums is asked for the first two alone).
Versions that are kept, or could not be removed, come last in the next passes and hold
no other up. It moves a package folder of the store before the
library a version replaced to `.work/legacy/`, and empties the trash's and
the legacy folder's days after their grace. Of the trash it deletes only files of
an original the catalog has as `deleted`, its grace counted from the last move
into its folder, and each only as what was recorded: the original, where it lay in
the trash as its deletion was noted, by its size and quick hash, and a file that
came with it, by the copy its record has. Any other file stays, one a person put at
the original's place that a late move took, one of which nothing is recorded, and
all of a folder while the disk its files lie on beside their place is away; the log
names each. retryStep of `retire` has it
wait for the job's next pass. A removal that keeps the title's files puts an
original in its version's folder back where it arrived before the folder
goes, where the catalog still knows that place (a source recorded before it
kept none); the folder of one whose place it does not know stays, said in the
removal's errors.

The verifier verifies each new version once, with `library.verify.new` on
(the default), every minute, in one instance at a time: a complete version
no one verified (the retire job, the fill run of a migration's checksums),
one at a time, the one completed last first (its files, written just now,
are the likeliest to be in the share's cache still, and its original the
nearest to being retired; those that wait are verified once the new ones
are, when packaging is quiet), in full — its chain and every
file's hash against its checksums — and notes it as the fill run does,
verified in full at the moment its verification began, only while the
version is what it read (complete, in that folder, of the package its
`package.json` names, and noted by no one meanwhile). It reads the library
and writes nothing in it, all of it on one connection, the one that holds
its lock, and a shutdown stops it at the files it is at, nothing noted (one
that comes once every file is hashed lets it note the version). A
version whose chain does not hold, whose checksums are pending, whose folder
lies outside the library or whose `package.json` is another package's, one
whose folder or package the catalog changed while it was read, and one whose
note could not be written, is left as it is, said in the log, and tried
again six hours later, twice as long each time after, a week at most (the
wait is kept in the catalog; that of a note that could not be written is the
process's); one that went, or that another verified, while it was read waits
for no one. A value of `library.verify.new` it cannot read is `on`, said in
the log.

A check of every file that failed, the verifier's or another's, is kept beside
the version (`db/migrations/091_failed_checks.sql`, without which the service
does not start): when, what did not hold, and when it is read again. A file
that is missing, another or not listed is a failure, so is one that can't be
read while its storage is there, a folder outside the library and another
package's `package.json`; pending checksums, a version that changed while
it was read and a listed file that the check missed though something lies there
(a folder in its place, a folder that is a link) only make it wait, and a storage
that is away leaves nothing. A version that failed counts as verified nowhere until a check of every file
begun after that one finds it whole, and while it stands nothing of its title
is deleted for good: no original in the trash, no folder a move left, no
superseded version, no package folder from before the library. A title an
admin removed goes as ever. `item.library` says of the version `failedAt`,
`failure`, `retryAt` and `lastWholeAt`.

A list of
originals to retire takes a version verified once at least, so it takes a
title processed again once the verifier has verified its new version. The
retire job checks the version again before it retires an original: its
chain alone within `library.verify.maxAge` of a full verification, every
file's hash after, and where the last check failed. A verification looks at four of the package's files at
once (in full it hashes them; of the chain alone it hashes the record and
reads the others' sizes): a package's files are many and most of them
small, and on a network share a file's open and first read cost more than
its bytes, so that read one after another the share mostly waits. Of
several files that do not hold it names the first by name, as reading them
one after another does.

### Files read again

With `library.verify.again` above `0`, the verifier also reads each complete
version and each original that is kept (present, or superseded and still
there) once the check that last found it whole is older than that many days;
an original never checked counts from the day it was recorded. A version no
one verified goes first, then a failed one whose wait is over, then the
longest unchecked. One file at a time, no quicker than `library.move.rate`,
within `library.move.window`, and resting while a title moves, which it asks
every ten seconds, in the middle of a file too; a file written while it
rested is read from its start, and a restart begins anew. The setting at
`0` ends a reading at the next such look, but not one of a failed version
while `library.verify.new` is on. A version is read by
the verifier's own check. An original is held against its size, its quick hash
and the hash of its record, or where that has none the one the catalog kept at
its first reading. It writes nothing in the library.

A kept original that fails is kept as a failed version is: its retirement ends
as a failed step, nothing of its title is deleted for good, and its state in
`item.library` stays, the line under it saying the failure. One that can't be
told, while its storage is there and holds titles, only waits, and holds up no
other. A title with a failing version or original is not moved by itself: it
stays, as `damaged`, until a check or a move finds it whole. While the failed
check is made again by itself (a version's with `library.verify.new` on or
`library.verify.again` above `0`, an original's with the latter), neither a new
version nor the storages set anew have the title read for a move. Where nothing
makes it again, each of these has the move read the title once: found whole it
goes, else it stays. `titles(check: FAILED)`,
`titles.csv` with `check=FAILED` and `zae catalog titles --check failed` list
the titles.

Once a title's original is retired, nothing reads it any more: reencodeItem
says so, naming the event (a better version is a new arrival:
`.work/replace` and replaceSource), packageItem refuses it (409), the retries
leave the steps that read it, a series' reset leaves its episode, and
validateItem says `retired` (or `lost` when its package's chain is broken).
A recorded title keeps its type and its parent (`IDENTITY_KEPT`). A recorded
extra is written once: its removal is its `extra-removed` event (its folder
goes after the grace), and it is not packaged again. The console reads what
the library holds of a title in `item.library` (its record, versions,
originals, events), and holds its originals with `holdOriginal`.

The migration of a catalog's store before the library is staged by the
schemas' `library-v2-from-catalog.py --platform` under
`.work/migration/<run>/`, and adopted by `POST
/api/library/migrations/<run>/adopt` (the service account and admins): unit
by unit, a series before its episodes, its guards checked (a package changed
since is stale), the planned renames made (an original into its version's
folder, named as the library names it; a title nothing packaged gets a
version taken in), the database changed as packaging-complete leaves it,
each action journaled in the run's `journal.jsonl`; a failure puts the
unit's renames back, and adopting again skips what is adopted. A plan that
puts an original anywhere else in the record is refused. `POST …/revert` replays the journal backwards while
the originals are not purged from the trash: it finds one there wherever the
retire job put it, or beside its place where the trash is on another filesystem, and
says of one it does not find whether it was deleted for good, was in no trash, or
can't be told of, its disk away. Both take
`{"items": ["<itemId>", …]}` to work on some units only. An item the
adoption itself marks changed (an extra it records) is projected again
within its unit; revert puts the staged projection back.

A revert looks for every file and folder of its unit before the first moves: at its
place in the library, in the trash, and where it was before the adoption. So it goes on
wherever one before it stopped, asked again as often as it takes, and one that can't
come to its end is refused with nothing moved. An original is told by its size and
quick hash, a file that came with it by the copy its record has.

| A revert stopped | On the disk | In the catalog | Asked again |
|---|---|---|---|
| after the events it undoes are deleted | all else in the library, or the trash | as adopted | goes on from there |
| with originals out of the trash | at their places in the library | as adopted, retired ones `deleted` still | found at their places |
| with moves undone, journaled or not | some at their places before the adoption | the same | found there; the rest is undone |
| with the database not committed | all at their places before the adoption | the same | the database alone |
| once it is committed | the same | as before the adoption | the folders left empty, and the journal's last line |

The retire job moves an old package folder aside only under the title's lock, which an
adoption and a revert hold, once it read the version and the journals of the runs again.

| Old package folder | |
|---|---|
| title's lock held by another | left for the next pass |
| version that took its place not there any more | left |
| adopted by a run whose journal has it adopted still, or a revert of it begun | left; asked again each pass |
| a run's folder, its `units/`, its journal, `.work/migration` or `.work` not to be read; `.work` empty | left; asked again each pass |

A line of a journal that a stop cut in the middle is skipped by who reads it, and ended
before the next is written.

| Refused, nothing moved | Named |
|---|---|
| another extra registered since at the old place of an extra's original | its id, the path |
| a file in the title's folder since that went back to staging, other than events and records | its path |
| no quick hash recorded, one file of the original's size in the trash and one at its place, or its old one | both paths |
| another file at the place of an original that lies in the trash, or of a file that came with it | both paths |
| another file, or a folder, where something goes back to | its path |
| an original that is not retired, or a file that came with it, in the trash | its path; the retire job's next pass puts it back |
| of a retired original only other files of its name in the trash | their paths |
| no quick hash recorded, and several files of its name and size in the trash | their paths |
| an original that is nowhere, or whose disk is away | which of it can be told |
| an extra's retired original not in the trash, the trash's grace not over | the extra, the folder of the trash, when it was deleted, when the grace ends |
| a file that came with an original not found, the trash away | why it can't be told |

| Reverted, and named in the answer (`reason`) and the journal | |
|---|---|
| an original with no quick hash recorded | told by its name and size alone |
| a file that came with an original, its record having no copy of it | told by its name alone; not put back where several are of that name |
| a file that came with an original and is nowhere | not put back |
| the same, another file at its old place | the folder of the trash it went to, the path |
| any file of the title's that stays in the trash; a trash that can't be read, all files being back | its path; why it can't |
| events and records written into the title's folder since it went back to staging | kept in the run's `since/<itemId>/<n>/` |
| an extra's original not in the trash, the trash's grace over | not put back; its row has it deleted still |
| the package of an extra an admin removed, its folder deleted | not put back |

The trash's grace is over for a revert when it is for the purge: `library.trash.grace`
after the end of the day (UTC) the original went into the trash; at once with `0`.

The moves of an adoption and of a revert overwrite nothing:

| Filesystem | A file | A folder |
|---|---|---|
| with a rename that overwrites nothing | by it | by it |
| without one (a network share) | hard link, then its first name goes | plain rename, which replaces no file |
| without either (a share, another user's file) | `failed`: where it lies, its place, the reason, the file's owner; to be moved by hand, then asked again | plain rename |

A tree written before 2026-10-08 is given the names the library gives its
files by the schemas' `library-v2-neutral-names.py` (an original in its
version's folder becomes `original.<ext>`, a subtitle file's copy in its
source's record `subtitle-<n>.<lang>….<ext>`, any other copy leaves the
record for the run's `removed/`), which changes no database. `POST
/api/library/migrations/<run>/names` (the service account and admins; the
tool's run is `neutral-names` unless it named another) points the catalog
at them by the run's `journal.jsonl`: for each item the run finished, in one
transaction under the item's lock, every row of the item naming a file the
run renamed or took out of the record (the asset of the title's file, a
source's place, a subtitle row, an extra's original, its diagnostics) names
it where it is now, and each of its recorded sources gets the name its
record gives its file and keeps no place among the arrivals. A row is
changed only while it names a file where it was, so calling it again changes
nothing. It takes `{"items": ["<itemId>", …]}` to work on some items only,
and answers `{"run", "items", "rows", "skipped": [{"itemId", "reason"}]}`:
how many items it took, how many rows it changed, and those it left and why
(one the run did not finish, one the catalog does not keep where the journal
has it, one a row of which would name a file that is not there). A journal
that names a file outside the folder of its item is refused whole (422), and
nothing changes; 409 while an adopt or a revert of the run runs.

A run staged beside the store before it (the schemas' `--originals link
--checksums pending`) is adopted the same way. A move of kind `link` gives
the file a second name where an original's move or a sidecar's would have
put it — a hard link, so the store before keeps playing its file and nothing
is copied; it needs both names on one filesystem, one mount of the share, and
says so when they are not. A failure, and a revert, take the second name away
and never the first; a first name removed since gets its file back. A version
whose package's checksums are pending is adopted complete and not verified:
its chain is held to the files and the bytes its `package.json` counted, and
since that proves no byte the retire job deletes no original on it (the
retirement fails saying so, and the original is kept). Once the schemas'
`library-v2-fill-checksums.py` has closed the chains, `POST
/api/library/migrations/<run>/checksums` (the service account and admins)
notes them by the run's `checksums.jsonl`: every version the tool filled is
verified in full at the moment it was, while it is what the tool left — the
catalog keeps it, complete and of that package, in the folder the journal
names, and its chain holds from the `package.json` the tool wrote. It takes
`{"items": ["<itemId>", …]}` to work on some items only, and answers `{"run",
"versions", "unchanged", "skipped": [{"itemId", "versionId", "reason"}]}`;
calling it again changes nothing. Where the library record holds subtitles the catalog
has no rows for — the migration's subtitles phase finds them with the
schemas' `library-v2-rebuild.py --compare --differences` and plans them in
the run's `subtitles-plan.json` — `POST /api/library/migrations/<run>/subtitles`
(the service account and admins) writes each planned row the catalog still
lacks, as it writes a package's: the path in the version's folder, the format
and language the package gives, its name or else its title as the label,
never the default, forced as the package says. Each row is looked at again in
its item's transaction, under the lock every writer of the item's versions
takes: the catalog keeps that version complete in that folder, the package
lists the subtitle there and says what the plan says of it, the file is there,
and no row of the item names that file or one of that language and file name;
any other row is left, with why. It takes `{"items": [...]}`, answers
`{"run", "rows", "unchanged", "skipped": [{"itemId", "path", "reason"}]}`,
journals each row in the run's `subtitles.jsonl`, and writes nothing when
called again. An original retired while the store before
still names it frees no space until that name is removed too.

### Styled subtitles and their fonts

The packager keeps a styled subtitle (ASS/SSA) as it is, its script beside
the subtitle's WebVTT file, and takes the fonts its original carried into
the package; `package.json` names them (a subtitle's `styled: {path,
format}`, the package's `fonts: [{path, format, names, sourceStreamIndex}]`)
and `packaging-complete` keeps them (migration 053): the subtitle's row its
script, the title's font rows the package's fonts. They are never a reason
for a package not to be taken: what of them the catalog cannot keep as the
record gives it — a font's name or a path with a NUL, which PostgreSQL's
text holds none of, a path longer than its column, an attachment's index no
integer column holds — is left out and logged, and so is one whose write
fails for any other reason (each write a savepoint of its own); the version
completes, and the package store's handover answers 200, with the rest. A
package made before the catalog kept them is registered from its record by
`POST /api/library/styled` (the service account and admins): for each title
with a packaged row — of those named, `{"items": ["<itemId>", …]}`, or with
none of every title that has a package — the record that row names (a
version's `package.json`, the package store's `manifest.json`) is read
again, and its subtitles' rows and its fonts written as `packaging-complete`
writes them, in the title's transaction under the lock every writer of its
versions takes, once that transaction has found the title and the same
packaged row again and holds both to its end: a title packaged again or
deleted while its record was read is left, and none of it written. It
answers `{"items", "subtitles", "fonts", "left", "skipped": [{"itemId",
"reason"}]}` — how many titles it read, how many rows it changed, how many
styled originals and fonts it left out, and the titles it left, why —
changes nothing when called again, and answers 503 without migration 053.
The export
(`db/export/library-export.sql`) says each subtitle's `styledPath` and
`styledFormat`, and each item's `fontAssets` (`[{"id", "versionId", "path",
"format", "names", "ordinal", "sourceStreamIndex"}]`), none on a catalog
without the migration.

`POST /api/library/projections` writes the items' projections now, in
either layout (the migration's verify runs before the layout is v2, which
the projector waits for): of those named, `{"items": ["<itemId>", …]}`, or
with `{}` of every recorded item, each whose `metadata.json` is not what the
projector would write now (rendered and compared byte for byte, its `asOf`
and `projectedBy` the file's own) or lacks an image it lists. It answers
`{"projected", "unchanged", "failed", "items": [{"itemId", "state",
"reason"}]}`, each named item or, with none named, each projected or failed;
a projected item's reason is `behind` when its time marks said so too (its
`databaseUpdatedAt`, its `libraryprojectedat`) and `shape` when they did not
(a projection of a shape from before). An item not recorded fails. 409 while
another projection runs.

A movie's or an episode's projection carries its marks as the catalog holds
them (`marks`): its chapters, each with its ordinal, and its intro, recap and
credits ranges, each with its detector, in the order of the timeline. A
version's `version.json` keeps the marks the version was made with, written
once; the analyzer, run again, or a person changes them later, and the
projection follows (migration 050 marks the title). A rebuild restores the
catalog's marks from the projection, and from the version that plays for a
projection written before it carried them. One written before is of another
shape: a refresh writes it again (`shape`).

### What a title has on disk

The catalog's list shows of each item what it has on disk, as the catalog
records it (GraphQL `Item.originalBytes`, `packageBytes` and `hasOriginal`):

- **`originalBytes`** is the size of its originals: its sources present, all
  of them (a version in parts has several; one removed or retired counts
  not), or, of a title whose file names no source (the legacy layout keeps
  none), its file with its size. Null when it has none: a title whose
  original was retired has its package alone. It is what lies on disk: every
  source present counts, an old file `replaceSource` kept beside the new one
  or superseded by it too, until the retire job retires it, which the retire
  job and the rules report don't take for the title's original. The rules report's `originalBytes` is the size of the original
  a title was packaged from, retired or not.
- **`packageBytes`** is the size of its package as its packaged row records
  it, which packaging-complete writes from its version's `package.json`
  (`sizeBytes`): the size the rules report shows (see
  [Library compliance](#library-compliance)). Null when it has none, as a
  title taken in without one.
- **`hasOriginal`** is whether it has its `originalBytes`. It is false as
  soon as its original is retired, while the file lies in the library's
  trash until `library.trash.grace` ends: the space is freed only then.

An episode another's file covers has no file and no package of its own: its
sizes are null, that file and its package counted once, on its holder, and
`hasOriginal` is its holder's (see
[One file, several episodes](#one-file-several-episodes)). A series, a season
and an album have no file of their own: all three are null. A page whose
sizes can't be read has all three null, each with an error, and its items
listed as they are. `items(hasOriginal: true)` lists the items that have an
original, `false` those that may have a file and have none (a title whose
original was retired, or that has no file; never a series, a season or an
album), in SQL with the other filters. The sizes of a page are read at
once, in one query however many items it lists (the console's 200), and
only when a field of them is asked; an item read on its own reads its own.
On a catalog without migration 040 a title's original is its file, and on
one without 045 no episode is covered.

### What the library takes

GraphQL `libraryStorage`, for admins, adds up what the library takes, from
what the catalog has recorded: no file and no folder is read for it.

```graphql
{ libraryStorage { packagesBytes originalsBytes extrasBytes titles unsized
    largest(limit: 50, offset: 0) {
      id title type year packageBytes originalBytes totalBytes unsized } } }
```

| Figure | Adds up | Recorded by |
|---|---|---|
| `packagesBytes` | every title's package in use, its packaged row | packaging-complete: its version's `package.json` (`sizeBytes`), with the legacy layout the files of its package's folder as it hands over |
| `originalsBytes` | a title's `originalBytes` (above), and the file of an extra that has its package | the scan, which writes a file's size when it changed; ingest (the size its caller gives); `replaceSource`; the retire job and a removal take an original off |
| `extrasBytes` | the package of every extra that is not removed, and the file of one that waits to be packaged | the extra's packaging-complete (the files of its package's folder); the scan and `addExtra` (its file) |

A title is a movie, an episode or a track, and all three count in the sums.
`titles` and `largest` are of movies and shows: a show is one row with its
episodes, a title's extras count with it, and an episode with no show above it
has none. In a row, `packageBytes` is the packages of the title and of its
extras, `originalBytes` its originals and its extras' files, waiting or kept,
and `totalBytes` the two. `largest` lists them by `totalBytes`, the largest
first and by id where two take the same, at most `limit` (1 to 200, else 50)
from `offset`.

- **Once each.** A file two titles share counts once in the sums and in the
  row of each. So does a file with several names (hard links): the scan
  records of every such name it meets which file it is
  (`com_nalet_katalog_filelinks`, migration
  `064_file_links.sql`, applied at startup), and a later scan that finds the
  name another file or size writes that. A name no scan has met counts on its
  own. With the v2 layout the scan walks the arrivals alone, so a name in a
  version's folder has no row, and neither has an extra's file outside the
  scan root. A device number can change at a new mount, which splits a pair
  until a full scan has met both names again.
- **Renamed or moved.** A plain file that is renamed or moved is a new title to
  the scan, and counts twice until its old title is removed.
- **Without a size.** A file or a package the catalog holds without its size
  (none recorded, or 0, which the scan writes for a file it could not read)
  is left out of the figures and counted in `unsized`, of the library and of
  its row.
- **Libraries.** The figures are of the whole catalog: a title counts whatever
  library it is in, and also one left in a library marked deleted.
- **Not in them.** A package being built or replaced, the library's records
  and their pictures, and any file the catalog does not know take room that no
  figure here says; the pictures kept in the database are part of the
  database's size. A title's file that went from disk without the catalog
  being told counts at its recorded size.

Nothing is kept between two asks: the sums are one query over the whole
catalog, made when one of their fields is asked, and a page of `largest`
another. Each adds up every recorded size, so both take longer as the library
grows, and each runs in a read-only transaction of its own with `work_mem`
32MB.

### Retiring the originals of a list

`library.originals` keeps every original unless it is `delete-after-package`,
and a list changes nothing of it: an admin who wants exactly the originals of
some titles gone names them in a dry run, `retireOriginals(items: [ID!])`
(GraphQL, admins), reads what it found (`retireRun`), and retires the titles
it found it would retire, `retireOriginals(fromRun: ID, dryRun: false)`. That
is the only way a run begins: it takes those titles alone, each checked
again, and a list of titles named is a dry run (`NAMED_TITLES`). A run holds
each title to what its dry run found of it: the same original, the same
version, and the same that retiring it gives up (what the package doesn't
carry of the original, and the files that go with it into the trash, kept
as a digest). A title that changed since is skipped, saying how ("it changed
since the dry run: its version is … now, and the dry run checked …"), as the
run checks it and again right before its event; so is one its dry run
checked longer ago than `library.retire.list.maxAge` (`24h`), and a run of a
dry run that finished longer ago is refused (`FROM_RUN`). The setting
`library.retire.list` says what a list may do: `off` (none runs), `dry-run`
(the default: a dry run, and a run is refused, `DRY_RUN_ONLY`) or `on`.

A run checks each title in the list's order, and retires the original of
each that holds every condition through the retire job's own path — its
claim (the step `retire` runs), the original checked against its size and
quick hash, the source's record and the version verified, its
`original-deleted` event recorded with what the package does not carry of
it, the original and its sidecars moved into `.work/trash/<day>/<sourceId>/`
(unlinked there with `library.trash.grace` `0`, once noted), the source deleted and the
catalog's rows repointed, the step done — on the word of the admin who
asked: the event's `by` and the source's `deletedBy` say `katalog-manager
(retireOriginals, by <subject>)`, its reason that an admin listed it. A dry
run checks every title and retires none: it says of each whether it would be
retired, of one it would what its package doesn't carry of the original (the
deletion gate's, "maxAudioChannels") and the files that go with it into the
trash, and touches nothing but the run's own rows. A title is retired only
when, in this order:

- it is a movie or an episode of the catalog whose file is its own (an
  episode another episode's file covers names that holder, whose original it
  is), and it is not held (`holdOriginal`);
- it has a complete version, verified once at least (the verifier verifies
  each new one), made of exactly one original, which is present (a version
  of several is retired by none: each of its originals is part of its
  package);
- no step that reads the original waits, runs or is to be retried, and it is
  not in the re-encode queue (queued, or sent);
- the [compliance check](#library-compliance) found it within every rule: it
  checked it against the rules both workers report now, of its current
  version (the records it read were that version's, read once it was
  complete), since the nightly check last fell due, and it was not marked to
  be checked again since; its records were read, it could hold it against
  every rule in force (none it couldn't for want of a bit rate, a bucket, a
  codec or a size), it breaks none, and processing it again can help;
- its version's folder is there, and its package has the surround of its
  original, as the retire job holds an original for it;
- what its package can't show is known: the catalog holds its chapters, and
  its picture area is measured;
- its original is a file of its own (no link) where the catalog says, under
  a root the retire path deletes under, of the size it recorded, and the
  trash is on its filesystem (else it would wait for its grace beside its place),
  unless `library.trash.grace` is `0`;
- its version's checksums are not pending (nothing would prove its package
  yet), the source's record verifies, no file beside the original would
  be lost with it (a subtitle paired after packaging), and the records tell
  what its package carries of the original's subtitles (as the retire job
  holds an original for it: a dry run skips it, "its package's record says
  nothing about its subtitles …"), and what its package lacks of it is
  nothing but what the master spec drops by design ("its package lacks what
  the master spec keeps: …");
- the episodes its file covers, of a file of several, are not held, and none
  has a step at work or is in the re-encode queue.

A run that retires checks a title once it may act on it, its pace kept and
the retire job's lock held, and the retire path asks the list again right
before it records the event, once it claimed the original and verified the
version, before and after it reads the original and its package whole, and
before it resumes a retirement a restart interrupted: what turned meanwhile
holds the title back. A title held back is skipped, saying
why, as the clause a sentence says after a colon ("its originals are held
(holdOriginal)", "the compliance check finds it breaks OVER_BITRATE_CAP");
the retire path checks the rest (the quick hash, the version's checksums) and
a mismatch fails the title, saying why, its original kept. A failure once the
event is recorded says so: the retire job finishes that retirement. A title
whose disk does not answer in its time (above) fails, saying so. A sidecar
another title's row or another original names too stays where it is, and
the retired title's row points at its copy all the same. The library's name
of an original is all a list retires: a file with a second name, a hard link
another tree shares, is retired by the library's name, moved into the trash,
and its other names are none of the library's — it frees no space while one
is left.

One run runs at a time, in one instance at a time (an advisory lock), in the
background: the mutation answers the run as it begins, it goes on when the
admin goes away, and a run a restart interrupted goes on where it stopped (a
retirement it claimed is resumed, asking the list again; one the retire job
called off meanwhile, as `keep` calls off one on the policy's word, is
checked anew; one whose event it recorded is finished, by the job or by it,
unless the title is held or changed meanwhile, as above;
an original deleted meanwhile on another's word is skipped, saying by whom).
`stopRetireRun` (admins) stops the run that runs after the title it is at,
its titles still to come left as they are, and answers it (`STOPPED`, its
`error` saying who stopped it); `library.retire.list` stops any run once it
is `off`, and a run that retires once it is no longer `on`, before the next
title. A title an error stops (the catalog out of reach) is tried again, ten
seconds later and then twenty, and failed after the third time, saying so;
the run goes on, and five titles failed so in a row stop it (`FAILED`).
Another list is refused while one runs (`RUNNING`), as one of no title
(`EMPTY`), of an id that is no title's (`BAD_ID`), of more than 10,000
(`TOO_MANY`), of titles and a dry run both (`BOTH`), of a run that is no dry
run done with a title it would retire (`FROM_RUN`), with `library.layout`
`legacy` (`LEGACY`) or without migration 052 (`UNAVAILABLE`). It retires one
original at a time, each while the retire job runs no pass (it holds the
job's lock), at most `library.retire.rate` a minute, the job's own pace: the
verifications read the share (four files at once), and no two titles are
read or moved in parallel. A dry run keeps no pace.

`retireRun` is the run begun last, running or not (null when none ran):
its `state` (`RUNNING`, `DONE`, `STOPPED` or `FAILED`, the last two with their
`error`), `dryRun`, the dry run whose titles it retires (`fromRun`), who
asked (`requestedBy`), when it began and ended, its titles counted (`total`,
`pending`, `retired`, `wouldRetire`, `skipped`, `failed`) and the size of the
originals it retired (of a dry run, would retire: `bytes`), and its titles a
page at a time, `items(first: 100, after: <position>, result: SKIPPED)`:
each with its `position` in the list, `itemId`, `title` (as a list names it,
"A Film (1991)"), `sourceId`, `versionId` (the version it was checked
against), `result` (`RETIRED`, `SKIPPED`, `FAILED`, `WOULD_RETIRE`; null while
it waits), `reason`, `bytes` and `at`.

## A title as one file

An admin takes a movie or an episode out as one file, at
`GET /api/manage/export/{itemId}`, with the admin's bearer or by a link of the
GraphQL mutation `requestExport`, whose ticket starts one download within 60
seconds. `exportOptions` says what can be had, and what the package lacks
against the original where the library keeps a record of the title.

`source=package`, the default, joins the package the title plays into a
Matroska file as it is sent, nothing encoded again: the best picture with its
HDR10 metadata, every audio track and 5.1 companion, every subtitle and those
attached since, the chapters, the poster as the cover, fonts and the title. The
file has no index, the answer no length and no ranges. Two joins run at a time
(`EXPORT_BUSY`), a join whose reader takes nothing for 5 minutes is ended, and
one that fails after its first byte breaks the connection. A service
that stops breaks its joins off the same way. For a client of HTTP/1.0 the
connection is reset, as a closed one would end its answer (505 where it can't
be). It takes `ffmpeg`,
which the image carries (`EXPORT_UNAVAILABLE` without it).

`source=original` sends the original with byte ranges, while it is kept.

A season or a series is refused (`EXPORT_NOT_ONE_FILE`). Each export is written
to the log: who, which title, from what, how many bytes, and how it ended. A
refusal of the route is JSON, `{"error": "…", "code": "…"}`.

## Configuration

A bearer's issuer is `SPRING_SECURITY_OAUTH2_RESOURCESERVER_JWT_ISSUER_URI` (or
`OIDC_ISSUER`). Its audience is checked only with `KATALOG_AUDIENCE_REQUIRED=true`, against
`KATALOG_AUDIENCE` (default `katalog`; the chart sets the instance's); otherwise any token of
the issuer is accepted, and its roles decide what it may do ([who may do what](#who-may-do-what)).
`NFS_ROOT` is an older name of `SCANNER_NFS_ROOT`. `TZ` (as `Europe/Zurich`; UTC when unset)
is the zone the nightly hours are read in, `scan.nightly` and `compliance.nightly`.

Every connection to PostgreSQL works in UTC, whatever the database's, the
role's or the URL's time zone says: many columns keep a time without a zone,
read as UTC.

Env vars mirror the previous service so existing manifests keep working — see
`internal/config/config.go`. Key ones: `SPRING_DATASOURCE_URL/USERNAME/PASSWORD`,
`SPRING_SECURITY_OAUTH2_RESOURCESERVER_JWT_ISSUER_URI`, `STREAM_SIGNING_KEY`,
`TMDB_API_KEY`, `SCANNER_NFS_ROOT`, `KAFKA_BROKERS`. An extra's file lives
under the media root, `LIBRARY_ROOT` (default `/var/lib/katalog/library`)
or `EXTRAS_ROOT` (default `/var/lib/katalog/extras`, a root the scanner
never walks). With the library's v2 layout the roots are the library's:
`LIBRARY_ROOT` (default `/var/lib/katalog`), `WORK_ROOT` (default
`<LIBRARY_ROOT>/.work`), `ARRIVALS_ROOT` (default `<WORK_ROOT>/incoming`, the
scan root) and `EXTRAS_ROOT` (default `<WORK_ROOT>/extras`). A root the
environment sets wins in either layout, and the layout is read where a root
is used, so switching it needs no restart. `MEDIA_VOLUMES` names every volume with
the folder it is mounted at ([Files by name](#files-by-name)). `LIBRARY_VOLUMES` names the
further volumes the libraries' folders may lie on, each with the folder it is
mounted at (`archive=/var/lib/katalog-volumes/archive,films=/var/lib/katalog-volumes/films`;
none when unset); the volume `media` is the share, and none may lie in the place
of another ([Libraries](#libraries)). The extras' topics are `<KAFKA_TOPIC_PREFIX>catalog.extra.queued`,
`.transcoded` and `.packaged`; where the broker creates no topic by itself
they must be provisioned.
The enricher reads `<KAFKA_TOPIC_PREFIX>catalog.item.discovered` in the
consumer group `KAFKA_ENRICHER_GROUP` (default `katalog-enricher`). Two
instances that share a broker each need a group of their own: a group two
instances share is led by one of them, which cannot see the other's topics
where the broker's ACLs keep them apart, and the other's enricher is given
no partition and enriches nothing.
It reads only while there is a TMDB key, `TMDB_API_KEY` or the setting
`tmdb.api_key`, looked for every 15 seconds, so a key saved or cleared needs
no restart. Without one the events wait on the bus, as long as the topic keeps
them; a title whose event expired is not enriched by itself. An event is
committed once it is handled. The event of a scan or an ingest leaves a title
whose `tmdb` step is done as it is, and sends it on.
`AUTH_DISABLED=true` turns off auth for local dev: every caller may then do
anything. It is the only way to: without an issuer, and without
`AUTH_DISABLED=true`, the server refuses to start.

Who may do what: `KATALOG_ADMIN_ROLE` (default `zaentrum-admin`, as the
portal's `PORTAL_ADMIN_ROLE`) is the role an administrator's token carries,
`KATALOG_ADDON_ROLE` (default `zaentrum-addon`) an addon's.
`KATALOG_ROLES_CLAIM` (default `realm_access.roles`, where Keycloak puts realm
roles) is where a token carries its roles, a dot-separated path into its
claims; one with an empty step stops the service at startup.
`KATALOG_SERVICE_CLIENTS` is a comma-separated list of the service account's
OIDC clients; unset, it is `KEYCLOAK_KATALOG_CLIENT_ID` (the client a
deployment gives the workers), else `zaentrum-manager`. Name only confidential
clients that mint tokens for themselves alone: any token issued to one counts
as the service account.

`TMDB_REFRESH_INTERVAL` (a Go duration, default `24h`; `0` or `off` turns it
off) is how often the people and titles the catalog holds are refreshed from
TMDB's change lists: each list (person, movie, tv) is read from its cursor up
to today and only what the catalog holds is refreshed; the cursor moves on once
a run went through. It idles while there is no TMDB key, and one instance runs
it at a time.

`KATALOG_CREDIT_ROLES` (a comma-separated list, by default every role:
`actor,creator,director,writer,producer,composer,cinematographer,editor`) are
the roles a title's credits follow TMDB in: TMDB's credits in them are read,
and a refresh drops a title's credits in any other role, as it drops those
TMDB no longer lists (a person no title credits after that is deleted, in the
deletion log). Anything in it that is not one of these roles stops the
service at startup with an error that says so.

The retries (see [The pipeline heals itself](#the-pipeline-heals-itself)):
`KATALOG_RETRY_MAX_ATTEMPTS` (default 3; 1 retries nothing by itself),
`KATALOG_RETRY_BACKOFF` (default `1m`), `KATALOG_RETRY_BACKOFF_MAX` (default
`1h`), `KATALOG_RETRY_INTERVAL` (default `30s`; `0` or `off` turns the
automatic retries and the reaper off) and `KATALOG_STEP_TIMEOUTS`
(`transcode=12h,package=3h`, over the defaults). A value that is no number or
duration, or a timeout of a step the pipeline does not have, stops the
service at startup with an error that says so.

## Develop

```bash
go build ./...
go test ./...                 # includes the GraphQL schema-binding test
go run ./cmd/server           # needs a reachable Postgres + the env above
```

Tests that touch the database need a PostgreSQL and are skipped without one.
Point them at a database where they may create and drop schemas; each test works
in a schema of its own and drops it afterwards. The test of the connections'
time zone makes a database of its own, so the URL's role has to be allowed to
create databases:

```bash
KATALOG_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable' go test ./...
```

The tests of a disk mounted twice need `KATALOG_TEST_MOUNTED_AGAIN`: where the
root of the disk with the temporary folders is mounted once more, as GitHub's
workflow does. Without it they run on macOS alone, which shows its data volume
at two paths.

The tests of a network share need `KATALOG_TEST_NETWORK_SHARE`: a folder on a
mounted share, a colon, and the same folder as its server has it. GitHub's
workflow mounts one from the runner itself. What Linux alone does with watched
folders (the limits of inotify, a disk mounted while a folder is watched) is
tested on Linux alone, so a change of `internal/folderwatch` counts as tested
only once the workflow has run.

They hold to no collation of the database's: a database of `C` and one of
`en_US` sort the same for them. CI runs them against PostgreSQL 17: GitHub's
workflow (`.github/workflows/build.yml`) with a `postgres:17` service, the
GitLab pipeline (`.gitlab-ci.yml`) with the image `$POSTGRES_IMAGE`
(`postgres:17-alpine` from Docker Hub unless set). An installation whose
runners pull through a mirror of its own sets the CI/CD variable
`POSTGRES_IMAGE` to the mirror's copy of the image; the repository names
none.

GraphQL endpoint: `POST /query`. Health: `/healthz`,
`/actuator/health/{liveness,readiness}`.

## Build the container

```bash
docker build -t zaentrum/katalog-manager .
```

A static non-root binary on `:8080`, and beside it `ffmpeg`, the release the
transcoder's and chino-stream's images pin, checked against its sha256 (the
build downloads it). The service starts without it too, as when run from
source. `KATALOG_TEST_IMAGE=zaentrum/katalog-manager go test
./internal/mediatool/` holds a built image to that release, as the workflow's
job `image` does. Build and push to your own registry.

## License

[MPL-2.0](LICENSE).
