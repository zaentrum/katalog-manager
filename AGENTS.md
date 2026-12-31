# katalog-manager

katalog-manager is the catalog's write and admin side: a Go service with a
GraphQL API (`/query`, the schema in `internal/graph/schema.graphql`) and REST
routes. It owns the catalog's PostgreSQL tables and applies its migrations
(`db/migrations/`) when it starts. Files enter the catalog through its scanner
and `POST /api/ingest`, extras through `POST /api/extras`; it enriches titles
and people from TMDB, drives the processing steps (analyzer, transcoder,
packager) over Kafka, and keeps artwork, settings, the library's records and
its compliance report. katalog-manager-ui and the portal use the GraphQL API
(on the platform also at `/api/manage/query`), the pipeline's workers and
chino-api the REST routes, and katalog-api reads the tables it writes.
How a change is proposed and what a pull request has to pass is in the
[guide to contributing](https://github.com/zaentrum/.github/blob/main/CONTRIBUTING.md);
what may be built is in [building from the specification](https://github.com/zaentrum/zaentrum/blob/main/AGENTS.md).

## Build

```sh
go build ./...
docker build -t katalog-manager .
```

It needs Go 1.24 (`go.mod`). The image builds a static binary in
`golang:1.24-alpine` with `GOTOOLCHAIN=local` and runs it on distroless (`cc`,
for ffmpeg's libraries) as a
non-root user, on port 8080, beside `ffmpeg`, the release the transcoder's and
chino-stream's images pin.

## Database connections

Nothing waits for a second connection of the pool while it holds one: enough
such holders wait for each other for good. A session lock held over work that
asks the pool takes its connection from `internal/dblock`, outside the pool,
and the work asks `dblock.Lost` between two things it does and stops once the
lock is gone; a transaction, open rows and a lock whose work all goes through
its one connection are asked through, never past.

One process opens at most its pool (`pool_max_conns` in the database URL,
else the larger of 4 and the number of CPUs), 14 connections of
`internal/dblock` (one per job that holds a lock, two for migration runs, one
for a question past a broken connection) and 3 more for the lock of the scans
and the builds of the search and title indexes.

The tests hold the service to the rule: every store of `storetest` watches its
pool and fails the test where a second connection was asked for, and
`internal/dblock/rule_test.go` lists who may keep one of the pool's.

## Test

```sh
go vet ./...
KATALOG_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable' go test ./...
```

The workflow `.github/workflows/build.yml` runs `go build ./...`, `go vet
./...` and these tests on every pull request and on main, against a
`postgres:17` service that trusts every connection. The tests that read and
write a catalog, most of them, need `KATALOG_TEST_DATABASE_URL`: a PostgreSQL
in which they may create and drop schemas. Each makes a schema of its own
(`internal/store/storetest`) and drops it; without the variable they are
skipped. The test of the connections' time zone makes a database of its own,
so the URL's role has to be allowed to create databases. The test that runs
`db/export/library-export.sql` through `psql` skips without `psql` on the
`PATH`. `internal/graph/schema_test.go` checks
that the GraphQL schema binds to its resolvers, as the service does at start.
The differential of the deletion gate against the schemas' record logic
(`internal/captions/differential_test.go`) and the comparisons of its port
with it, answer by answer (`internal/library/contract_port_test.go`,
`contract_rows_test.go`, `contract_short_test.go`, `contract_disk_test.go`),
need `python3`; the test that
runs the schemas' validator on a library a retirement wrote in
(`internal/library/contract_e2e_test.go`) and the second differential, of
the gate's reading of a source record against that validator
(`internal/library/schema_differential_test.go`), need a `python3` with `jsonschema`
and `referencing` (`pip install "jsonschema[format-nongpl]>=4.23"
referencing`; `KATALOG_TEST_PYTHON` names another python). Without them
they are skipped, except in CI (`CI` set), where they fail. The two longest
comparisons, `TestThePortAnswersAsTheContract` and the second differential,
have a job of their own there (`comparisons`). Every other test runs in the
job `test`, in groups that run beside each other (`.github/testgroups.py`):
the slow packages each apart, `internal/library` and `internal/itemactions` in
parts by the checksum of a test's name, and every other package in `others`,
so a new test or package is in a group without being named. Each package gets
20 minutes (`go test -timeout 20m`); the first differential takes 10 to 13 of
them. The check `build` is green only if every group is and the tests that ran,
with those of `comparisons` and `speed`, are each test `go test -list` names,
once. A test has to pass in any part of its package: it sets up what it needs
itself. All of them
together, as `go test ./...` runs them, need more than go test's 10 minutes
for the library (`-timeout 40m`). CI runs both differentials once
more on an arm64 runner (the job `fused`),
where the compiler fuses a multiply and an add into one; Go 1.24 does not
on amd64, not even for x86-64-v3 (`GOAMD64=v3` fuses from Go 1.25 on).
`KATALOG_TEST_FUSED=1` has `TestTheBuildFusesAMultiplyAndAnAdd` fail
unless the build fuses, and so `TestTheChecksArithmeticRoundsEachProductFirst`,
which that job runs too (the compliance check's arithmetic).

The speed tests of the list of titles (K.C33,
`internal/graph/titleviews_speed_test.go`) and of the missing episodes (K.C40,
`internal/graph/episodegaps_speed_test.go`) make a catalog of 60,000 episodes
and 8,000 movies and fail where a page takes a second. The one of the matches
to check (K.C48, `internal/graph/matchchecks_test.go`) makes 60,000 movies, 700
of them with a sign and 600 that people say are the wrong one, and fails where a
page takes more than a fifth of a second. They have a job of their own (`speed`), with nothing running beside them, and `go test
-short` skips them.

The tests of an export (L.C17, `cmd/server/export_test.go`) join small
packages they generate, with `ffmpeg` and `ffprobe` on the `PATH` (a build of
ffmpeg with libx265, as the image's: the workflow takes both out of the
Dockerfile's stage `media-tool`); without them they are skipped, except in CI,
where they fail.

The workflow's job `image` builds the image and holds its `ffmpeg` to that
release (`KATALOG_TEST_IMAGE`, a built image, runs the same test anywhere).

## Run it

```sh
createdb -h 127.0.0.1 -U postgres katalog
psql -h 127.0.0.1 -U postgres -d katalog -f schema-postgres.sql
psql -h 127.0.0.1 -U postgres -d katalog -v ON_ERROR_STOP=1 -f schema-extra.sql
SPRING_DATASOURCE_URL='postgres://postgres@127.0.0.1:5432/katalog' AUTH_DISABLED=true go run ./cmd/server
curl -fsS http://localhost:8080/healthz
```

The two files are the base schema, from the platform's chart
(`operator/platform/chart/files/sql/` in zaentrum-operator); the first reports
one view that only the second can make. The service applies its own
migrations on top and answers GraphQL at `POST /query`, on `SERVER_PORT`
(8080). With `AUTH_DISABLED=true`, or with no issuer set, every caller may do
anything; with `OIDC_ISSUER` set, a bearer of it is checked and its roles
(`KATALOG_ADMIN_ROLE`, `KATALOG_ADDON_ROLE`) decide what it may do. Without a
TMDB key (`TMDB_API_KEY`) the refresh from TMDB idles; without
`KAFKA_BROKERS` no event is sent or read, and the retries idle. The library's
folders are `LIBRARY_ROOT` and the roots beside it, which the README's
Configuration names. The reference demo serves the GraphQL API at
`/api/manage/query` of its address, behind its sign-in
([how it is deployed](https://github.com/zaentrum/zaentrum/blob/main/docs/reference-demo.md)).

## What the tests leave unchecked

- Kafka: events go to a fake writer, and no test talks to a broker.
- `zae`: the commands of `internal/capability/catalog.json` are run against
  the service (`cmd/server/capability_test.go`, `capability_title_test.go`,
  `capability_libraries_test.go`, `capability_scans_test.go`,
  `capability_settings_test.go`, `capability_pages_test.go`,
  `capability_series_test.go`, `capability_missing_test.go` and
  `capability_moves_test.go`), not through `zae`, and portal-api's rules for
  a descriptor are not held to it here.
- TMDB, fanart.tv and OMDB answer from fake servers. `internal/chaptersdb`
  and `internal/stream` have no test file of their own, but tests run both:
  `internal/tmdb/chaptersdb_test.go` runs the ChaptersDB client against a
  stand-in server, and `cmd/server/routes_test.go` checks who may open the
  console's live stream (`/api/manage/stream`) and that it answers as
  `text/event-stream`. What the stream sends is untested.
- The base schema: the tests make the tables from their own copy of the part
  the service touches (`internal/store/storetest`), not from the chart's files.
- CI runs PostgreSQL 17; the platform's chart runs PostgreSQL 16.
- Storage: the scanner, the library and retiring originals are tested in
  temporary folders, not on the platform's shared storage. A second storage
  (`internal/storage/storagetest`) is a temporary folder too: a share whose
  server is off is stood in for by accesses that block, no real network mount
  is, and a stale handle or a full disk is an error the test returns.
- A file of a title is asked for through `internal/storage`, never through `os`:
  a test fails otherwise (`TestL_C23_NoFileIsAskedForBesideTheStorages`). What
  deletes, moves or marks something has a test with the storage away in each of
  `storagetest.Ways`.
- `TestWriteTheProjectionFixture` only writes a fixture, with
  `KATALOG_PROJECTION_FIXTURE` set; it is skipped otherwise.
