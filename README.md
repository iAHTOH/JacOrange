# JacOrange

[Русский](README.ru.md) · [PostgreSQL schema (Russian)](doc/01-database.md)

JacOrange indexes torrents from 25 trackers in PostgreSQL. One Go binary
includes 26 parsers (two for Bitru), a web UI, Lampa search, Jackett JSON,
Torznab XML, the Prowlarr API, statistics and synchronization.

Three things it does that a plain indexer proxy does not:

- **Cloudflare bypass is part of the program.** Challenges are solved by Byparr
  speaking the FlareSolverr `/v1` protocol, and per-domain detection is
  automatic — a tracker that goes behind Cloudflare starts being routed through
  it without a config change. The official Docker image ships Byparr and a local
  gost proxy; an external FlareSolverr/Byparr is still supported.
- **Embedded UI.** Pages, styles, fonts and icons ship with the application.
  The panel needs no CDN. PostgreSQL runs separately.
- **Parser health is visible.** `/trackers` shows every parser's last run, the
  route it actually took and whether its session still authorizes — so a tracker
  that quietly stopped returning records shows up without anyone reading a log.

Ported from the C# project [jacred](https://github.com/jacred-fdb/jacred) and
still compatible with it, but no longer a translation of it: the Cloudflare
stack, the authorization handling and the parser dashboard are specific to this
port.

## Origin and license

JacOrange is a fork of [jacred-go](https://github.com/trinity-aml/jacred-go),
itself a port of the C# project [jacred](https://github.com/jacred-fdb/jacred).
The license is the GNU General Public License v3; `LICENSE` is the original text
of the upstream project, unchanged, and stays that way — this fork is
distributed under the same terms. What the fork changes: the storage engine
(PostgreSQL with unique publication URLs and merging by info-hash at query time), the Cloudflare
solver (Byparr speaking the FlareSolverr protocol, bundled into the Docker
image) and the P2P module.

## Table of Contents

- [Screenshots](#screenshots)
- [Quick Start](#quick-start)
- [Configuration](#configuration)
- [Web UI](#web-ui)
- [Parser Endpoints](#parser-endpoints)
- [Search API](#search-api)
- [Stats API](#stats-api)
- [Sync API](#sync-api)
- [Database Admin Endpoints](#database-admin-endpoints)
- [Dev/Maintenance Endpoints](#devmaintenance-endpoints)
- [Config Hot-Reload](#config-hot-reload)
- [Search Result Caching](#search-result-caching)
- [Parser Logging](#parser-logging)
- [Cron Examples](#cron-examples)
- [Debug and Profiling](#debug-and-profiling)
- [Data Directory](#data-directory)
- [Utility Endpoints](#utility-endpoints)
- [Releases (CI)](#releases-ci)

---

## Screenshots

![JacOrange UI: torrent search, trackers, stats and settings](screenshots/collage.png)

<sub>Individual screenshots: [search](screenshots/search.png) · [trackers](screenshots/trackers.png) · [stats](screenshots/stats.png) · [settings](screenshots/settings.png)</sub>

## Quick Start

You need **PostgreSQL** and a binary from [Releases](https://github.com/iAHTOH/JacOrange/releases)
or Go 1.26.12 or later to build from source. From the repository root:

```bash
go build -o ./Dist/jacorange ./cmd
cp -n init.yaml.example init.yaml
```

Create a database named `jacorange` owned by the `jacorange` role. Edit the
existing section of `init.yaml`. Example for a local PostgreSQL server:

```yaml
postgres:
  dsn: "host=127.0.0.1 port=5432 dbname=jacorange user=jacorange"
  max_conns: 15
```

If a password is required, pass `PGPASSWORD` in the process environment.
JacOrange creates tables and indexes on startup. For trigram search, the role
needs permission to create `pg_trgm`, or a database administrator can install it
beforehand. Startup fails with an empty `postgres.dsn` or an unreachable database.

Run `./Dist/jacorange` from the directory containing `init.yaml`. In another terminal:

```bash
curl -fsS http://127.0.0.1:9117/health
curl -fsS "http://127.0.0.1:9117/api/v1.0/torrents?search=Interstellar"
```

Open the [panel](http://127.0.0.1:9117/), change the temporary password on
first login and run a parser from `/trackers`. An empty array `[]` means no
matches yet. The example enables live search and disables scheduled parsing.
For automatic collection, configure [cron](#cron-examples).

## Build for all platforms

```bash
chmod +x build_all.sh
./build_all.sh
```

Builds binaries for all supported platforms into `Dist/` and creates a release archive:

```
Dist/
  jacorange-linux-amd64
  jacorange-linux-arm64
  jacorange-linux-arm
  jacorange-linux-386
  jacorange-darwin-amd64
  jacorange-darwin-arm64
  jacorange-windows-amd64.exe
  jacorange-windows-arm64.exe
  jacorange-windows-386.exe
  jacorange-freebsd-amd64
  jacorange-freebsd-arm64

jacorange-{version}-{gitSHA}.tar.gz   ← binaries + init.yaml.example
                                     (the web UI is embedded into each binary via //go:embed)
```

Build with Go 1.26.12 or later (`CGO_ENABLED=0`). PostgreSQL is required at runtime.

---

## Configuration

Configuration file: `init.yaml` in working directory.

### Global Settings

```yaml
listenip: "any"              # IP to bind; "any" or empty = every interface
listenport: 9117             # Listening port
apikey: ""                   # Search key for Lampa, Jackett, Torznab and Prowlarr
devkey: ""                   # Key for /dev, /debug, /cron, /jsondb (X-Dev-Key or ?devkey=)
allow_unauthenticated_local: false # true — legacy: local IPs without a key (closed by default)
trusted_proxies: []          # Reverse-proxy IP/CIDRs trusted for X-Forwarded-For/Proto
allowed_origins: []          # Allowed CORS origins; empty = same-origin only
log: true                    # Enable logging
logParsers: false            # Global gate for per-tracker parser logs (both must be true)
maxreadfile: 200             # Cap on index keys one search may read (0 = no cap)
search_timeout_ms: 10000     # Time limit for one local index search
mergeduplicates: true        # Merge duplicate torrents from different trackers
mergenumduplicates: true     # Merge numeric ID variations
openstats: true              # Collect stats and serve tracker and torrent data
opensync: true               # Enable /sync/fdb/torrents (V2 protocol, no auth)
opensync_v1: false           # Enable /sync/torrents (V1 protocol, no auth)
web: true                    # Serve web UI (index.html, stats.html, settings.html)
timeStatsUpdate: 90          # Rebuild stats.json every N minutes
memlimit: 0                  # Soft Go memory target in MB (0 = no limit)
gcpercent: 50                # GC frequency: lower = more GC, less peak RAM (default 50)
```

### Panel Account (login)

The panel (`/`, `/settings`, `/stats`, `/trackers`, `/docs`, `/schedule`) and
`/admin/*` require a login. There is exactly one account — the administrator.
The Lampa protocol (`/api/v1.0/torrents`, `/api/v1.0/qualitys`,
`/api/v1.0/conf`), Torznab/Prowlarr (`/api/v2.0/*`, `/torznab/api`, `/api/v1/*`),
`/health`, `/version`, `/lastupdatedb` and `/sync/*` are unchanged. `/cron/*`,
`/dev/*`, `/debug/*` and `/jsondb/*` require an administrator session, `devkey` or
`apikey` regardless of IP; being on a local/private address is not authentication
(`allow_unauthenticated_local: true` restores the legacy local access).

Where the login and password come from (first match wins):

1. `JACORANGE_AUTH_USER` / `JACORANGE_AUTH_PASSWORD` environment variables — set
   them in `docker-compose.yml`:

   ```yaml
   services:
     jacorange:
       image: ghcr.io/iahtoh/jacorange:latest
       environment:
         - JACORANGE_AUTH_USER=admin
         - JACORANGE_AUTH_PASSWORD
   ```

   While `JACORANGE_AUTH_PASSWORD` is set the panel cannot change the password —
   it says so ("set in docker-compose");
2. `auth.password_hash` in `init.yaml` — a bcrypt hash written by the panel's
   password change form;
3. nothing set — `admin` / `admin`, and until the password is changed the panel
   shows nothing but the change form (same rule when compose sets `admin`/`admin`).

```yaml
auth:
  enable: true                 # false — login off (open panel, as before)
  login: "admin"               # administrator name (env JACORANGE_AUTH_USER wins)
  password_hash: ""            # bcrypt; filled by the panel's password change
```

Logging in issues a signed `jacorange_session` cookie (HttpOnly, SameSite=Lax,
30 days; `Secure` over HTTPS or with `X-Forwarded-Proto: https` from a proxy listed
in `trusted_proxies`). The signing key
lives next to `init.yaml` in `.auth-key` (0600), so sessions survive restarts.
A password change rotates the signature and closes every other session. New
passwords must be at least 8 characters; after 10 failed attempts from one
address the login is throttled (30 seconds, growing up to 15 minutes).

Changing the password or the login invalidates all old cookies. Forgot the
password — delete `auth.password_hash` from `init.yaml` (or unset the environment
variables) and log in as `admin`/`admin`.

### Memory Limits

Control Go runtime memory usage. Essential on VPS with limited RAM.

```yaml
memlimit: 1500   # Soft Go memory target in MB; GC becomes very aggressive near the limit
gcpercent: 50    # Go's GOGC knob: 50 = GC at +50% heap growth (default 50, Go default is 100)
```

**Recommended settings by RAM:**

| VPS RAM | `memlimit` | `gcpercent` |
|---------|-----------|-------------|
| 1 GB    | `700`     | `20`        |
| 2 GB    | `1500`    | `30`        |
| 4 GB+   | `0`       | `50`        |

`memlimit: 0` leaves the Go runtime setting intact. This soft target excludes
Byparr, gost and PostgreSQL. The server uses 50 for `gcpercent <= 0`.

`maxreadfile` bounds the cost of a single search: a very broad query can match
thousands of index keys, and the cap limits how many of them one request may
expand (0 = no cap).

### CloudFlare Bypass (embedded Byparr / external FlareSolverr)

CloudFlare challenges are solved by a service speaking the FlareSolverr v1
protocol — [Byparr](https://github.com/ThePhaseless/Byparr),
`flaresolverr/FlareSolverr`, or anything compatible. The official
`ghcr.io/iahtoh/jacorange` image already contains Byparr (Camoufox/Playwright)
and gost: supervisor starts them next to JacOrange inside one container, bound
to loopback only. The Go binary itself launches no browser; it POSTs a JSON
command to the service and replays the answer. An external solver can still be
selected explicitly with `flaresolverr.url`.

Which trackers need it is decided at runtime by auto-detection (see below), not
by a list: the domains currently hinted in `init.yaml` are megapeer, nnmclub,
bitru, mazepa, selezen, anistar and anifilm, while rutracker and kinozal are
CF-gated too but left to auto-detect.

```yaml
flaresolverr:
  enable: true                        # false = CF-gated trackers are not fetched at all (503)
  url: "http://127.0.0.1:8191/v1"     # default for embedded Byparr; may be omitted
  max_timeout: 90000                  # maxTimeout per request, ms (outer HTTP timeout = +20 s)
  max_concurrent_solves: 0            # 1 serializes solves, 0 = default (2). Applied at startup.
```

How it works:

1. The first request to a CF-gated domain is sent to the service as
   `{"cmd":"request.get","url":"...","maxTimeout":90000}` (logins as
   `request.post` with `postData`). The service passes the CF managed challenge
   and returns `solution.response`, `solution.cookies`, `solution.userAgent` and
   `solution.status`.
2. The cookies (`cf_clearance` included) and the User-Agent are cached in memory
   for 60 minutes per domain and persisted to `Data/cookie/<domain>.json`, so a
   quick restart reuses them. That file holds both halves of a domain's session:
   the solver cookie/UA and the tracker login cookie.
3. Every subsequent request for that domain replays those cookies over the normal
   HTTP path (fast path, honouring `globalproxy`). Only on a fresh CF challenge
   (403 or interstitial markers in the body) is the service asked again.
4. Inside the official image supervisor owns the browser and gost lifecycle
   and restarts a failed process automatically.

The fast path is **not** `net/http`: it uses [bogdanfinn/tls-client](https://github.com/bogdanfinn/tls-client) with a Chrome TLS fingerprint. CloudFlare fingerprints the TLS ClientHello (JA3/JA4) and the HTTP/2 header order, so a Go handshake replaying a cookie that a real Chrome earned is a visible mismatch — the cookie is valid and the request still gets challenged. This applies to every CF tracker, not just the hard ones.

Compose example for an existing PostgreSQL server. Put `init.yaml` and
`crontab` in `./jacorange-data` and grant UID/GID `1000:1000` write access.
Set `listenip: "any"` inside the container and use a database host reachable
from the container in `postgres.dsn` (`127.0.0.1` points to the container itself).

```yaml
services:
  jacorange:
    image: ghcr.io/iahtoh/jacorange:latest
    shm_size: "1gb"
    ports:
      - "127.0.0.1:9117:9117"
    volumes:
      - ./jacorange-data:/data
    environment:
      - PGPASSWORD
      - JACORANGE_AUTH_USER
      - JACORANGE_AUTH_PASSWORD
      - JACORANGE_UPSTREAM_PROXY
      - JACORANGE_NNMCLUB_PASSKEY
    restart: unless-stopped
```

Embedded Byparr is available to JacOrange at `http://127.0.0.1:8191/v1`, and
gost at `socks5://127.0.0.1:1080`. Only port `9117` is published. The same local
gost serves both JacOrange's `globalproxy` traffic and the Byparr browser, so
they share an external IP. An external solver can still be configured through
`flaresolverr.url`.

The retired `flaresolverr_go:` block (`browser_backend`, `browser_path`,
`driver_path`, `chrome_version`, `headless`) is still parsed so an existing
`init.yaml` loads, but it is ignored — there is no local browser left to
configure. A legacy one-line `flaresolverr: "http://host:8191/v1"` is still
understood and means `enable: true` plus that URL.

#### Auto-detection

CloudFlare detection is automatic — `fetchmode` in `init.yaml` is now an optional hint, not a requirement. When any parser's standard request returns a CF interstitial page (markers like `<title>Just a moment`, `cf-browser-verification`, `window._cf_chl_opt`), the Fetcher:

1. Logs `cf-auto: detected CloudFlare on <domain> — future requests will use flaresolverr`.
2. Flags the domain in an in-memory + on-disk registry (`Data/temp/cf_auto.json`).
3. Transparently retries the same request through the external solver in the same call — the caller gets the real response.
4. Routes every subsequent request for that domain through flaresolverr automatically (skipping the wasted standard roundtrip).

Setting `fetchmode: "flaresolverr"` explicitly still works; it just saves the very first wasted request. POST requests are auto-promoted too: when CF rejects a POST, the original body never reached the upstream API, so the retry through flaresolverr (which obtains `cf_clearance` and re-issues the POST over the normal HTTP path with the browser's UA) is safe.

Registry entries persist across restarts and age out after 30 days (any domain that's gone quiet that long is rechecked from scratch). To inspect or clear the registry manually, use `/admin/cf-domains` (see [Database Admin Endpoints](#database-admin-endpoints)).

```yaml
Megapeer:
  fetchmode: "flaresolverr"   # optional: skip the first detection roundtrip for known CF sites
  host: "https://megapeer.vip"
```

If a previously-flagged site stops using CF, either wait 30 days or `curl -X DELETE 'http://127.0.0.1:9117/admin/cf-domains?domain=megapeer.vip'`. A circuit breaker also puts a domain into a 3-minute cooldown after a flaresolverr solve failure to prevent retry storms.

### Self-Update (OTA)

jacorange can update itself from the GitHub releases of `iAHTOH/JacOrange`.
Nothing reaches out to GitHub by default: the periodic check is off until
`enable: true` is set, and the "Проверить" button on the settings page (or
`POST /admin/update/check`) asks on demand. With the background check on, it
asks the GitHub API once per `check_interval` for the latest tag, compares it
with the version stamped into the binary (`server.Version`, set by
`build_all.sh`) and shows the result on the settings page. The downloaded asset
(`jacorange-<os>-<arch>`) is verified against `checksums.txt` of the same
release before anything is replaced.

How an update is applied depends on where the process runs:

* **In a container with `/var/run/docker.sock`** (Docker OTA): a short-lived
  helper container runs `docker compose pull` and `docker compose up -d
  --no-deps <service>` for the compose service the running container belongs
  to. Docker recreates the container and the process comes back on the new
  image. Requires an image from a registry (a locally built `jacorange:local`
  has nothing to pull) and the socket reachable by the container user, e.g.
  `group_add: ["<docker gid>"]`. The compose project directory and `/data` must
  be bind mounts — the helper reads the compose file by its host path and
  reports progress through `/data/.ota-status`.

  The release workflow publishes a public multi-arch image on every tag,
  `ghcr.io/iahtoh/jacorange:<tag>` and `:latest`, with the version stamped
  from the tag, so the whole setup is:

  ```yaml
  services:
    jacorange:
      image: ghcr.io/iahtoh/jacorange:latest
      volumes:
        - /srv/jacorange:/data
        - /var/run/docker.sock:/var/run/docker.sock
      group_add: ["<gid of /var/run/docker.sock>"]   # stat -c %g /var/run/docker.sock
  ```

  With that in place the "Установить" button in the panel (or
  `POST /admin/update/apply`) does the whole update: pull, recreate, restart —
  nothing to do by hand. Reference the image by `:latest` (not by a pinned
  tag), otherwise `compose pull` fetches the same version again.
* **On a host** (binary): the executable is replaced in place and the process
  re-executes itself (same PID, systemd sees no restart).
* **In a container without the socket**: nothing to replace — the panel only
  reports that a newer version exists.

```yaml
update:
  enable: false            # periodic background check; off (default) = only the "Проверить" button
  check_interval: 6h       # pause between checks ("6h", "30m"); < 1m is clamped to 1m
  prerelease: false        # also consider alpha/beta/rc releases
  github_token: ""         # raises the 60 req/h anonymous GitHub API limit; not exposed by the public config view
  docker: true             # allow Docker OTA through /var/run/docker.sock
  auto: false              # install without asking, in the 03:00–05:00 window; a failed version is not retried
```

Administrator endpoints:

| Endpoint | Description |
|---|---|
| `GET /admin/update` | Updater status: versions, `update_available`, changelog, `update_mode` (`docker` / `binary` / `container`), `ota.phase` |
| `POST /admin/update/check` | Ask GitHub now; answers with the updater status JSON |
| `POST /admin/update/apply` | Start the update: `202 {"status":"restarting","mode":"docker"}` for Docker OTA, or the binary swap; errors come back as `{"error":"no_update"\|"in_container"\|"not_writable"\|"local_image"\|"no_docker"\|"busy"}` |

```bash
curl "http://127.0.0.1:9117/admin/update"
curl -X POST "http://127.0.0.1:9117/admin/update/check"
curl -X POST "http://127.0.0.1:9117/admin/update/apply"
```

### On-Demand Search (livesearch)

Live search is enabled in `init.yaml.example` and disabled if the section is
absent. By default it uses `bitru`, `kinozal`, `nnmclub`, `rutracker`,
`rutrackerru` and `uztracker`. Set `livesearch.trackers` to restrict the list.
Lampa card searches use year and content type hints. `/api/v1.0/qualitys`
always returns the current table immediately and refreshes it in the background
when live search is enabled.

```yaml
livesearch:
  enable: true                 # false (default) = the index is the only answer, as before
  timeout_ms: 8000             # client wait budget, ms; background work has a separate budget
  cache_seconds: 600           # window between background refreshes of one query; 0 disables the memo
  # trackers: []               # omit/empty = every tracker that supports live search; a non-empty list is an allowlist
```

How it behaves:

1. Local search first — `torrents`, the Jackett endpoint, Torznab and Prowlarr
   all go through the same path. When the local snapshot has visible rows,
   Lampa gets it immediately while trackers refresh the database in the
   background. When nothing is visible (the index is empty or every row was
   hidden by the dead-torrent filter), the Lampa request does not return an
   instant `[]`: it waits for the live lookup (up to `timeout_ms`) and returns
   the fresh rows in that same response; the query cache window does not
   suppress such an empty refresh. Lampa responses are not cached while
   `livesearch` is on, so the next request re-reads the index and sees rows
   saved by the background lookup.
2. Torznab and Prowlarr keep the old behaviour: synchronous lookup only for an
   empty result, with the caller waiting at most `timeout_ms`. With `livesearch`
   off every endpoint answers from the index and ordinary cache only.
3. The lookup runs on its own context, not the request's: a client that got its
   snapshot or hung up does not cancel a fetch whose rows would have answered
   the next caller.
4. One query is refreshed once per `cache_seconds` window and never twice at the
   same time — Lampa fans a single title out over several endpoints within
   milliseconds of each other, and each of them would otherwise walk into the
   trackers again.
5. The background lookup stores rows as each tracker answers; still-running
   fetches finish (up to `2 × timeout_ms`, or at least
   `2 × (flaresolverr.max_timeout + 20s)` when the solver is enabled), so the
   next request for that title reads an updated index.
6. Trackers that need a magnet read off the topic/details page fetch those in
   parallel. Trackers with a daily account limit — kinozal (details views) and
   bitru (`.torrent` downloads) — keep a shared daily quota in PostgreSQL
   (`tracker_quotas`). Background sweeps stop at 80% of the learned daily
   limit, leaving the remaining 20% for LAMPA live search; live search may use
   up to 100%. When the tracker reports its limit, the number is learned and
   stored in the database. A live lookup that succeeded is stored with its
   magnet, so the next request for the same title is answered from the index
   without spending quota.
7. **A tracker's limit is a wait, not an empty answer.** Each parser keeps a
   window opened by the tracker's own refusal and every path consults it before
   sending anything — a sweep and a client query alike:

   | tracker | what opens the window | how long |
   |---|---|---|
   | kinozal | the daily view cap answering (`раздач в сутки`) | 30 min, then the learned daily quota blocks until reset |
   | bitru | the daily download limit page (`Достигнут суточный лимит скачиваний`) | until the next local day |
   | nnmclub | HTTP 503/429 on a `.torrent` download | 5 min |
   | nnmclub | the sweep's rate-limit page (session throttle) | while the sweep holds it |
   | rutracker | HTTP 429/503 on the search/topic page | 5 min |

   While a window is open the tracker is not contacted at all and the lookup
   reports `waits: <tracker>: waiting for … to lift — next attempt after 12:40
   (4m12s left)`; that line is a wait, not a failure, so a capped tracker does
   not read as a broken one. nnmclub downloads are paced one every 1.2 s for the
   same reason — batching them was what earned the first 503.
8. **Dead torrents disappear from the next request.** While `livesearch` is on,
   the HTTP(S) trackers in a magnet are checked in the background with an
   announce probe (`event=stopped`, `numwant=0`) for rows returned to Lampa. The
   first response always carries the snapshot immediately; when a tracker says
   `unregistered torrent`/`torrent not registered` or reports zero peers, the
   next request no longer includes that row. The verdict lives in memory only
   (alive — 30 min, dead — 6 h, unknown — 5 min), the database is untouched and
   there is no full scan. A UDP tracker or an unknown answer (Cloudflare,
   passkey, network error) keeps the row visible. The filter applies to every
   search output — Lampa, Jackett, Torznab, Prowlarr and `/api/v1.0/qualitys`;
   while `livesearch` is on, Torznab/Prowlarr responses are not cached so a
   hidden row cannot return from a stale cache.

9. **UzTracker and its passkey for Lampa.** Magnets served to Lampa get a local
   JacOrange announce proxy (`/tracker/uztracker/announce`). TorrServer
   announces to it, and JacOrange fills in the UzTracker passkey from the raw
   database record and forwards the announce to the tracker. The passkey never
   appears in a magnet or API response, and the proxy accepts only
   local/private addresses. The dead-torrent filter also uses that passkey
   internally when checking UzTracker. Torznab/Prowlarr and `/sync` keep
   getting cleaned magnets.

10. **NNM-Club and TorrServer.** Set `JACORANGE_NNMCLUB_PASSKEY` in the JacOrange
    environment to add `/tracker/nnmclub/announce` to NNM-Club magnets for Lampa.
    TorrServer must be able to reach the JacOrange address in the magnet.
    The proxy accepts local/private requests only and adds the key server-side.
    Without the variable the proxy is omitted. A passkey error alone does not
    mark a torrent dead. NNM-Club and Kinozal releases can also use public
    fallback trackers for peer discovery.

Per-tracker budget: the search page is one request, and up to
`liveSearchRows` (4–12) results are stored per lookup — the rest the sweep will
pick up.

`GET /cron/quicksearch?tracker=kinozal&query=Микки 17` runs one tracker's lookup
directly and reports how many rows it added, which is the way to check a parser
without a client.

### Track Enrichment (ffprobe)

Off by default. When enabled, the server analyses torrents with **ffprobe** and
stores the media streams on the record's `ffprobe` field, which also fills
`languages`. The analysis is native — `ffprobe` is downloaded on first start
into `Data/` (verified against the publisher's checksum, and a PGP signature
where one is published), so no external service is involved.

```yaml
tracks: false          # Master switch; everything below is inert while false
tracksdelay: 20000     # Random delay between analyses, ms
tracksatempt: 5        # Attempts per torrent before giving up
tracksmod: 0           # 1 = only recent torrents (skips the two oldest passes)
trackslog: false       # Write Data/log/tracks.log
tracksinterval:
  task0: 180           # Minutes between passes over older torrents
  task1: 60            # Minutes between passes over the last 24 hours
```

Five passes run concurrently, split by how old a record is — the last 24 hours,
the last month, the last year, everything older, and records whose `updateTime`
is recent but whose `createTime` is not. `task1` paces the first of those;
`task0` paces the rest (each pass waits `task0 + N` minutes). With
`tracksmod: 1` the two oldest passes never run, which is the setting to use if
enrichment is only wanted for fresh releases.

`tracksatempt` doubles as the merge parameter for every parser — it is passed to
`MergeTorrent`, so lowering it also reduces how often an existing record is
re-analysed.

Two keys are kept only so an existing `init.yaml` still loads, and are read by
nothing: **`trackscategory`** and **`tsuri`**. Both belonged to the TorrServer
era, before the native analyzer; `tsuri` still defaults to
`http://127.0.0.1:8090`, which is not contacted.

### P2P node

`p2p.enable: true` starts a DHT node. The [example](init.yaml.example) uses
UDP port `6881`; publish `6881:6881/udp` in Docker to accept incoming traffic.
Set `p2p.external_addr` to a reachable `host:port` for the `x.pe` magnet hint.
Inspect the node with `GET /admin/p2p/status`.

### Sync (Multi-Instance)

```yaml
syncapi: "http://other-instance:9117"   # URL of remote JacOrange to sync from
synctrackers:                           # Sync only these trackers (empty = all)
  - "Kinozal"
disable_trackers:                       # Never sync these trackers
  - "Mazepa"
syncsport: true                         # Sync sport torrents
syncspidr: true                         # Enable spider (metadata-only) sync
```

### Per-Tracker Settings

Each tracker section is optional — defaults are used if omitted.

```yaml
Kinozal:
  host: "https://kinozal.guru"   # Override default host; also what stored record URLs are keyed by
  alias: ""                      # Mirror to send requests to, while host stays the record key.
                                 # Honoured by kinozal, korsars, animelayer, torrentby, rutracker.
  cookie: ""                     # Session cookie as an alternative to login
  useragent: ""                  # Override the UA on standard-mode requests. Required when cookie
                                 # holds a cf_clearance copied from a browser: CF binds that cookie
                                 # to the exact UA that earned it.
  login:
    u: ""
    p: ""
  parseDelay: 7000              # Delay between category/page requests in ms — the only pacing knob
  fetchmode: ""                 # "flaresolverr" skips the first CF-detection roundtrip (a hint only)
  insecureSkipVerify: false     # Accept invalid/expired TLS certificates
  log: false                    # Log this tracker's requests
  useproxy: false               # Use the unpatterned globalproxy entry (see Proxy below)
```

**Default hosts:**

| Tracker | Default Host |
|---------|-------------|
| Megapeer | `https://megapeer.vip` |
| TorrentBy | `https://torrent.by` |
| Kinozal | `https://kinozal.guru` |
| NNMClub | `https://nnmclub.to` |
| Bitru | `https://bitru.org` |
| Toloka | `https://toloka.to` |
| Mazepa | `https://mazepa.to` |
| Rutracker | `https://rutracker.org` |
| RuTrackerRU | `http://rutracker.ru` |
| UzTracker | `https://uztracker.me` |
| Selezen | `https://use.selezen.club` |
| Lostfilm | `https://www.lostfilm.tv` |
| Animelayer | `https://animelayer.ru` |
| Anidub | `https://tr.anidub.com` |
| Aniliberty | `https://aniliberty.top` |
| Knaben | `https://api.knaben.org` |
| Anistar | `https://anistar.org` |
| Anifilm | `https://anifilm.pro` |
| Leproduction | `https://www.le-production.tv` |
| Korsars | `https://korsars.pro` |
| Ultradox | `https://ultradox.vip` |
| Viruseproject | `https://viruseproject.tv` |
| Anibelka | `https://anibelka.com` |
| Rudub | `https://rudub.world` |
| SubsPlease | `https://subsplease.org` |

### Proxy

```yaml
globalproxy:
  - pattern: "\.onion"           # Regex: apply proxy when URL matches
    list:
      - "socks5://127.0.0.1:9050"
      - "http://proxy.example.com:8080"
    useAuth: false
    username: ""
    password: ""
    BypassOnLocal: true          # Parsed and written back, but nothing reads it
```

The official image runs embedded gost on `socks5://127.0.0.1:1080`. Point
JacOrange at that local proxy to keep the upstream credentials out of
`init.yaml`:

```yaml
globalproxy:
  - pattern: ".*"
    list:
      - "socks5://127.0.0.1:1080"
    BypassOnLocal: true
```

Set `JACORANGE_UPSTREAM_PROXY` to the upstream URL (including credentials if
needed). Without it gost acts as a direct local proxy.

`pattern` and the per-tracker `useproxy` are two different mechanisms. A
`pattern` scopes its entry to the URLs that match it and applies to every
tracker, opted in or not. An entry with **no** `pattern` is the default proxy,
and that is the one — the only one — that `useproxy: true` selects. So the
`\.onion` entry above never carries a tracker's ordinary traffic, however that
tracker sets `useproxy`.

> **Keep the browser and HTTP requests on the same egress IP.** `cf_clearance`
> is bound to the address that solved it. In the embedded setup Byparr and
> JacOrange both use the same local gost, so the IP matches. If an external
> solver uses a different address from the direct/proxied JacOrange requests,
> every cookie replay and login POST gets challenged again.

---

## Parser Endpoints

`/cron/*` requires an administrator session, `devkey` or `apikey`. With a
configured `devkey`, pass it from the environment: `curl -H "X-Dev-Key: $DEVKEY" URL`.
Examples below omit credentials. A typical `parse` response:

```json
{
  "status": "ok",
  "fetched": 150,
  "added": 12,
  "updated": 5,
  "skipped": 133,
  "failed": 0
}
```

Multi-category parsers also include `"by_category": [...]`.

### Parsing Strategies

There are five distinct parsing strategies across the 26 parsers:

#### 1. Single-page (`page=N`)

Parse exactly one page. Default is page 0 (most recent) for most trackers; Bitru defaults to page 1.

**Trackers:** Selezen, Bitru, Kinozal, NNMClub, RuTracker, RuTracker.RU, UzTracker, TorrentBy, Toloka, Korsars, Ultradox, Anibelka

> Note: Bitru, Kinozal, NNMClub, RuTracker, TorrentBy, Toloka also support task-based parsing (see §4 below). The `parse?page=N` endpoint is available as a single-page fallback.

```bash
# Parse the latest page (default)
curl "http://127.0.0.1:9117/cron/kinozal/parse"

# Parse a specific page
curl "http://127.0.0.1:9117/cron/kinozal/parse?page=3"
```

#### 2. Multi-page (`maxpage=N` or `limit_page=N`)

Parse N pages starting from the first. `0` means unlimited (all pages).

**Trackers:** Megapeer (`maxpage`, default 1), Animelayer (`maxpage`, default 1), Anistar (`limit_page`, default 0 = all), Leproduction (`limit_page`, default 0 = all), Viruseproject (`limit_page`, default 1; 0 = all)

```bash
# Megapeer/Animelayer: default = 1 page
curl "http://127.0.0.1:9117/cron/megapeer/parse"

# Parse up to 5 pages
curl "http://127.0.0.1:9117/cron/megapeer/parse?maxpage=5"

# Anistar/Leproduction: default = all pages (limit_page=0)
curl "http://127.0.0.1:9117/cron/anistar/parse"

# Limit to 3 pages
curl "http://127.0.0.1:9117/cron/anistar/parse?limit_page=3"
curl "http://127.0.0.1:9117/cron/leproduction/parse?limit_page=3"
```

#### 3. Page range (`parseFrom=N&parseTo=M`)

Parse pages from N to M inclusive.

**Trackers:** Anidub, Aniliberty, Selezen

```bash
# Parse pages 1 to 5
curl "http://127.0.0.1:9117/cron/anidub/parse?parseFrom=1&parseTo=5"

# Parse only page 1 (single page)
curl "http://127.0.0.1:9117/cron/selezen/parse?parseFrom=1&parseTo=1"

# Aniliberty also returns lastPage in response
curl "http://127.0.0.1:9117/cron/aniliberty/parse?parseFrom=1&parseTo=3"
```

#### 4. Task-based (incremental, recommended for large trackers)

For large trackers with hundreds of category pages. Works in three steps:

1. **Discover** all pages by category and year → stores tasks in `Data/{tracker}_tasks.json`
2. **Parse all** discovered tasks (can be interrupted and resumed)
3. **Parse latest** — shortcut to parse only the most recent N pages

**Trackers:** Selezen, Bitru, Kinozal, NNMClub, RuTracker, TorrentBy, Toloka, Korsars, Ultradox, Anibelka

```bash
# Step 1: Discover all pages and build task list (run once or periodically)
curl "http://127.0.0.1:9117/cron/kinozal/updatetasksparse"

# Step 2: Parse all discovered tasks (can take a long time)
curl "http://127.0.0.1:9117/cron/kinozal/parsealltask"
curl "http://127.0.0.1:9117/cron/kinozal/parsealltask?force=true"  # re-visit pages already done this cycle

# Or: Parse only the latest N pages (quick daily update)
curl "http://127.0.0.1:9117/cron/kinozal/parselatest"           # default pages=100 (kinozal); others default pages=5
curl "http://127.0.0.1:9117/cron/kinozal/parselatest?pages=10"

# Fallback: parse a single known page
curl "http://127.0.0.1:9117/cron/kinozal/parse?page=0"
```

Task state is persisted — an interrupted `parsealltask` resumes from where it
stopped, and it resumes across midnight. Progress belongs to a **sweep cycle**
(`Data/temp/<tracker>_parseAllCycle.json`), not to a calendar day: a page is
outstanding until the current cycle has visited it, and the cycle rotates only
once every page has been. A page whose fetch keeps failing is given up on after
three consecutive tries, so one broken page cannot hold a cycle open forever.

**`parse` and `parsealltask` share one run flag.** They drive the same session,
the same re-login path and the same rate limit, so they are not allowed to sweep
at once: whichever starts second answers `{"status":"work"}` and logs that it
was skipped. The deployed schedule runs `parsealltask` every few minutes against
a sweep that takes hours, so during a full sweep the shorter `parse` is skipped
for its whole duration — a tracker can therefore look idle on `/trackers` for
hours while it is in fact working. A `work` answer never overwrites the last
real result on that page, for the same reason.

#### 5. Full vs. incremental (`fullparse=true/false`)

**Tracker:** Anifilm only

```bash
# Incremental: only new/updated since last run (default)
curl "http://127.0.0.1:9117/cron/anifilm/parse"
curl "http://127.0.0.1:9117/cron/anifilm/parse?fullparse=false"

# Full re-parse: all pages
curl "http://127.0.0.1:9117/cron/anifilm/parse?fullparse=true"
```

---

### Per-Tracker Parse Reference

#### Megapeer
```
GET /cron/megapeer/parse
  maxpage=N   (default 1) — parse up to N pages
```

#### Anidub
```
GET /cron/anidub/parse
  parseFrom=N   (default 0) — page range start
  parseTo=M     (default 0) — page range end
```
Without parameters: parses only page 0.

#### Aniliberty
```
GET /cron/aniliberty/parse
  parseFrom=N   (default 0) — page range start
  parseTo=M     (default 0) — page range end

Response includes: { ..., "lastPage": 42 }
```
Without parameters: parses only page 0.

#### Animelayer
```
GET /cron/animelayer/parse
  maxpage=N   (default 1)
```

#### Anistar
```
GET /cron/anistar/parse
  limit_page=N   (default 0 = parse all pages)
  limitPage=N    (alias)
```

#### Anifilm
```
GET /cron/anifilm/parse
  fullparse=false   (default) — only new/updated since last run
  fullparse=true    — re-parse all pages
```

#### Anibelka
```
GET /cron/anibelka/parse
  page=N   (default 0) — parse single page

GET /cron/anibelka/updatetasksparse
GET /cron/anibelka/parsealltask
GET /cron/anibelka/parselatest
  pages=N   (default 1)
```
Anime-only phpBB tracker, no login. Five forums under its "Скачать аниме" menu (32 Универсальные, 33 С озвучкой, 34 С субтитрами, 36 Полнометражки, 37 PSP), 15 topics per listing page, pagination via `?start=N`. There are no magnets in the markup: each topic carries exactly one `.torrent` attachment, so the parser downloads it and derives the magnet from the info dict — two requests per topic, hence a conservative `parseDelay`.

**Do not add credentials for this tracker.** A logged-in `.torrent` download embeds the account's personal passkey in the announce URL, and that passkey would then be copied into every magnet this instance serves over the search API and `/sync`. Anonymous downloads produce the same info hash and login grants no extra topics.

#### Rudub
```
GET /cron/rudub/parse
  limit_page=N   (default 10, max 100) — pages per videoformat
```
Ex-BaibaKoTV Russian dubbing tracker, cp1251, card layout on `browse.php`. Only **HD 1080 and 2160** are fetched at all (`videoformat=4` and `5`); 720p and SD are never requested rather than parsed and discarded. `rudub.world` is the configured host and redirects to whichever numbered mirror is live (`r4` today, and `r3` is already dead) — use it rather than pinning `rN.rudub.world`.

The listing carries **no magnets**: each card links a `.torrent` at `download2.php?id=N`, and the magnet is derived from it. A stored magnet is reused whenever the title is unchanged, so a pass only downloads what is new.

**`TorrentBytesToMagnetNoTrackersErr` is mandatory here.** Every `.torrent` embeds a `passkey` in its announce — verified on *anonymous* downloads too, where two different torrents came back carrying the same key. Appending announces as `tr=` would republish it through the search API, torznab and `/sync`.

Credentials are optional and that is measured, not assumed: on 2026-09-25 both the listing and `download2.php` answered a guest in full. Upstream requires a login, so the site may gate again — `download2.php` answering **HTTP 200 with an HTML body** is the signal, and it aborts the run with `work_login` rather than producing one failure per row.

`relased` comes only from a `(YYYY)` group in the title. Upstream falls back to the card's upload year; across two live pages only 2 of 60 titles carried a year at all, and that one said 2022 on a card uploaded in 2025 — so the fallback would stamp a wrong year on ~97% of records, and Jackett matches years within ±1. The cost of leaving it 0 is exclusion from `/api/v1.0/qualitys` only.

#### SubsPlease
```
GET /cron/subsplease/parse
  pages=N   (default 2) — pages of f=latest to walk

GET /cron/subsplease/parseshows
  limit=N   (default 50, max 200) — shows per batch
  reset=true — restart the catalogue sweep from the top
```
Public anime release group, one JSON API, no account and no Cloudflare. `parse` walks `/api/?f=latest`; `parseshows` sweeps `/shows/` (1203 shows on 2026-09-25) a batch at a time through `/api/?f=show`, continuing from a cursor in `Data/temp/subsplease_shows.json` — airing shows from `/api/?f=schedule` are processed first, so a run cut short has spent its budget where releases actually appear. A show's numeric `sid` is scraped once from its page and then cached, which halves the requests on later sweeps.

Only **1080p** is stored: every release is also published at 480/540 and 720, and keeping all three would put three records under one name for the same episode. The size comes from the magnet's `xl=` parameter, so no `.torrent` is ever fetched. Magnets keep their `tr=` announces — these are public trackers (nyaa.tracker.wf, opentrackr) with no passkey, unlike mazepa or anibelka.

The API answers **HTTP 200 with a `limit_reached` body** when it throttles. That is reported as status `rate_limited` and, on the first page, as an error rather than an empty success — a throttled run and a quiet day are otherwise indistinguishable.

#### Bitru
```
GET /cron/bitru/parse
  page=N   (default 1) — parse single page

GET /cron/bitru/updatetasksparse      — discover all category pages
GET /cron/bitru/parsealltask          — parse all discovered tasks
GET /cron/bitru/parselatest
  pages=N   (default 5) — parse latest N pages only
```
`Bitru.login.u/p` is used: the parser posts the `takelogin.php` form, stores the
`uid`/`pass` session in `Data/cookie/bitru.org.json` and reuses it for browsing
and `.torrent` downloads. BitruAPI shares that session. `download.php` requests
are spaced 3 seconds apart; Bitru's "Чуть помедленнее!" page (HTTP 404) is
treated as a rate limit and retried after a pause instead of losing the row.

#### BitruAPI
```
GET /cron/bitruapi/parse
  limit=N   (default 100) — number of recent items to fetch via API

GET /cron/bitruapi/parsefromdate
  lastnewtor=YYYY-MM-DD   — fetch items newer than this date
  limit=N                  (default 100)
```

#### Kinozal
```
GET /cron/kinozal/parse
  page=N   (default 0) — parse single page

GET /cron/kinozal/updatetasksparse
GET /cron/kinozal/parsealltask
  force=true   — re-parse all tasks even if marked updated today

GET /cron/kinozal/parselatest
  pages=N   (default 100, max 100) — scan unfiltered pages 0..N-1 per category, no year filter
```
Login required for browsing, not just for magnets: every path except `/login.php`, `/rss.xml` and `/robots.txt` redirects to `login.php?m=5`. The host moved from `kinozal.tv` (DNS gone) to `kinozal.guru`, and the site rebranded "Кинозал.ТВ" to "Кинозал.GURU" at the same time. Since 2026-09-26 it sits behind a CloudFlare **managed challenge**, and `/login.php` is no longer an exception — `login.php`, `takelogin.php` and `browse.php` all answer 403 with `cf_chl_opt`. A clearance is obtainable (one cold solve returns `cf_clearance`), so the tracker works, but login has to go through the same fetcher as everything else. No `fetchmode` hint is set: auto-detect promotes the domain on the first challenge.

#### Knaben
```
GET /cron/knaben/parse
  from=N            (default 0) — offset in results
  size=N            (default 300) — results per page
  pages=N           (default 1) — number of pages to fetch
  query=string      — search query
  hours=N           (0 = ignore time filter) — only items from last N hours
  orderBy=string    (default "date") — sort order
  categories=a,b,c  — comma-separated category filters
```

#### Leproduction
```
GET /cron/leproduction/parse
  limit_page=N   (default 0 = parse all pages)
```

#### Lostfilm
```
GET /cron/lostfilm/parse            — parse main catalog (latest releases)

GET /cron/lostfilm/parsepages
  pageFrom=N   (default 1)
  pageTo=N     (default 1)

GET /cron/lostfilm/parseseasonpacks
  series=SeriesName   — parse all season packs for a specific series

GET /cron/lostfilm/verifypage
  series=SeriesName   — verify parsed data for a series

GET /cron/lostfilm/stats            — Lostfilm-specific stats
```

**`failed` here means "episodes with no magnet", not "errors".** Listings are
public but magnets are not, and the same empty result is what an episode with no
release looks like — so on an old catalogue this number is normally large and
permanent. A genuinely dead session is reported separately, as `work_login` with
HTTP 500, by a gate that fetches the homepage and reads the account pane before
the run starts.

#### Mazepa
```
GET /cron/mazepa/parse   — no parameters, walks its category list

GET /cron/mazepa/updatetasksparse
GET /cron/mazepa/parsealltask
GET /cron/mazepa/parselatest
  pages=N   (default 5)
```
Login required (`Mazepa.login.u/p`). The site moved to SEO paths in Jul 2026 and dropped magnets from its listings; they are now resolved from each row's `dl.php` attachment, which is served to logged-in users only — anonymous listings carry no `dl.php` links at all, so without credentials every row is discarded and the run reports `fetched=0` with no error. Magnets are built **without** announce URLs on purpose: mazepa stamps the account's passkey into every attachment it serves, and magnets get republished through the search API, torznab and `/sync`. Already-stored magnets are reused, so only genuinely new rows cost a `.torrent` download.

#### NNMClub
```
GET /cron/nnmclub/parse
  page=N   (default 0)

GET /cron/nnmclub/updatetasksparse
GET /cron/nnmclub/parsealltask
GET /cron/nnmclub/parselatest
  pages=N   (default 5)
```

#### RuTracker
```
GET /cron/rutracker/parse
  page=N   (default 0)

GET /cron/rutracker/updatetasksparse
GET /cron/rutracker/parsealltask
GET /cron/rutracker/parselatest
  pages=N   (default 5)
```
Login required (`Rutracker.login.u/p`). CF-gated since Jul 2026: a managed challenge covers every forum path except `/forum/index.php`, login included. No `fetchmode` hint is set — auto-detect promotes the domain on the first challenge — and the external solver (the `flaresolverr` section) is what clears it in practice. A challenged run reports `status: "cf-challenge"` with HTTP 500 rather than a silent empty result.

#### RuTracker.RU

`GET /cron/rutrackerru/parse?page=1` is separate from rutracker.org.
Use `RuTrackerRU` for settings. Login is optional. Supports live search.

#### UzTracker

`GET /cron/uztracker/parse?page=1` requires authentication (`UzTracker.login`).
Supports live search and the local TorrServer announce proxy.

#### Korsars
```
GET /cron/korsars/parse
  page=N   (default 0)

GET /cron/korsars/updatetasksparse
GET /cron/korsars/parsealltask
GET /cron/korsars/parselatest
  pages=N   (default 5)
```
phpBB-mod tracker (films / series / cartoons), 24 forum IDs hardcoded. Login required (`Korsars.login.u/p`); magnets are inline in the listing so no extra `dl.php` round-trip per torrent.

#### Ultradox
```
GET /cron/ultradox/parse
  page=N   (default 0)

GET /cron/ultradox/updatetasksparse
GET /cron/ultradox/parsealltask
GET /cron/ultradox/parselatest
  pages=N   (default 5)
```
Listing-then-detail tracker, no login. Six sections: `serial-hd`, `hd`, `rufilm`, `camrip`, `webrips`, `anime`. Listing rows expose placeholder magnets with empty btih, so the parser follows each title link to the detail page where every quality variant has a full info-hash. One torrent record is stored per quality variant. Sid/pir are placeholder values (1) — the site doesn't expose peer counts. The host moved `ultradox.top` (dead) → `ultradox.onl` → `ultradox.vip`; each 307s to a numbered mirror (`002.ultradox.vip` today, `021.ultadox.space` before) — follow the redirect, don't hardcode the mirror. `ultradox.onl` answers `503` unless the `Referer` is a search engine (google/yandex pass; its own origin does not); this is not a CF challenge and flaresolverr does not help, so the parser sends the required browser headers itself. `ultradox.vip` has no such gate — measured on `/serial-hd/`, the full 18-row listing with and without a `Referer` — which is why it is the configured host; the headers stay as insurance, since the gate belongs to a host rather than to the site. Stored record URLs are built from a frozen `recordHost` (`ultradox.onl`), **not** from the configured host: per-row dedup is by URL, so a host move would otherwise re-add the entire tracker. TLS certificates are valid again, so `insecureSkipVerify` is off.

#### Viruseproject
```
GET /cron/viruseproject/parse
  limit_page=N   (default 1; 0 = unlimited, scan all category pages)
```
Listing-then-detail tracker, no login. K2/Joomla layout. Categories: `serials`, `movies`, `documentary`, `cartoons`, `reality-show`. Pagination via `?start=N` (step 10). Each detail page exposes one or more `.torrent` attachments per quality variant — the parser downloads the file and computes the magnet/infohash. **One record per quality variant**. Title format: `<itemTitle>[ (year)] [<videoQuality>] [<resolution>]` — year is appended only when missing from itemTitle, resolution defaults to `[400p]` when not parseable from the .torrent filename, `<videoQuality>` comes from the "Качество видео" extra field (`WEBRip`, `WEB-DLRip`, `PDTVRip`, `DVDRip`, …). Date stored from the page header (`itemDateCreated`).

#### Selezen
```
GET /cron/selezen/parse
  parseFrom=N   (default 0) — page range start
  parseTo=M     (default 0) — page range end

GET /cron/selezen/updatetasksparse      — discover all pages
GET /cron/selezen/parsealltask          — parse all discovered tasks
GET /cron/selezen/parselatest
  pages=N   (default 5) — parse latest N pages only
```
Without parameters `parse` parses only page 1.

#### Toloka
```
GET /cron/toloka/parse
  page=N   (default 0)

GET /cron/toloka/updatetasksparse
GET /cron/toloka/parsealltask
GET /cron/toloka/parselatest
  pages=N   (default 5)
```

Toloka's phpBB rotates its `toloka_sid` on essentially **every** request, and a
stale sid is answered with `302 → /login.php`, which reads exactly like a
refused session. The parser therefore carries each response's `Set-Cookie`
forward — into the next request and into the stored session — instead of
replaying the cookie it got at login. Before that fix a run was refused within
seconds of logging in and re-authenticated once per category.

`download.php` is rate-limited hard (HTTP 429 with a 17-byte body); the retry
ladder absorbs it, at roughly 3 minutes per category. A cold category is ~90
downloads because the listing carries no magnets.

#### TorrentBy
```
GET /cron/torrentby/parse
  page=N   (default 0)

GET /cron/torrentby/updatetasksparse
GET /cron/torrentby/parsealltask
GET /cron/torrentby/parselatest
  pages=N   (default 5)
```

---

## Search API

### `GET /api/v1.0/torrents`

Full-text torrent search.

**Query Parameters:**

| Parameter | Aliases | Type | Description |
|-----------|---------|------|-------------|
| `search` | `q` | string | Full-text search in title and name fields |
| `altname` | `altName` | string | Search in original/alternative name |
| `exact` | — | bool | Exact match instead of fuzzy |
| `type` | — | string | Content type: `фильм`, `сериал`, `аниме`, `музыка`, etc. |
| `tracker` | `trackerName` | string | Filter by tracker name (e.g. `Kinozal`) |
| `voice` | `voices` | string | Filter by dubbing studio or voice |
| `videotype` | `videoType` | string | Video format filter (e.g. `hdr`, `sdr`) |
| `relased` | `released` | int | Release year (e.g. `2023`) |
| `quality` | — | int | Quality code: `480`, `720`, `1080`, `2160` |
| `season` | — | int | Season number |
| `sort` | — | string | Sort order: `date`, `size`, `sid` |

```bash
# Basic search
curl "http://127.0.0.1:9117/api/v1.0/torrents?search=Interstellar"

# Filter by tracker and quality
curl "http://127.0.0.1:9117/api/v1.0/torrents?search=Dune&tracker=Kinozal&quality=1080"

# Anime by season
curl "http://127.0.0.1:9117/api/v1.0/torrents?search=Naruto&type=аниме&season=5"

# Exact title match
curl "http://127.0.0.1:9117/api/v1.0/torrents?search=Inception&exact=true"
```

**Response:**

```json
[
  {
    "tracker": "Kinozal",
    "url": "https://kinozal.guru/details.php?id=123456",
    "title": "Дюна / Dune (2021) BDRip 1080p",
    "size": 15032385536,
    "sizeName": "14.0 GB",
    "createTime": "2021-11-15 12:30:00",
    "updateTime": "2021-11-15 12:30:00",
    "sid": 350,
    "pir": 12,
    "magnet": "magnet:?xt=urn:btih:...",
    "name": "дюна",
    "originalname": "dune",
    "relased": 2021,
    "videotype": "sdr",
    "quality": 1080,
    "voices": "Дублированный",
    "seasons": "",
    "types": ["фильм", "зарубежный"]
  }
]
```

### `GET /api/v1.0/qualitys`

Paginated listing of quality metadata.

| Parameter | Default | Description |
|-----------|---------|-------------|
| `name` | — | Filter by name |
| `originalname` / `originalName` | — | Filter by original name |
| `type` | — | Filter by type |
| `page` | `1` | Page number |
| `take` | `1000` | Items per page |

### `GET /api/v1.0/trackers`

Available tracker slugs for discovery and filters (respects `synctrackers` and
`disable_trackers`, sorted case-insensitively).

### `GET /api/v2.0/indexers`

Jackett-style indexer discovery: aggregate `id=all` plus one entry per available
tracker from `/api/v1.0/trackers`.

```bash
curl "http://127.0.0.1:9117/api/v2.0/indexers"
```

### `GET /api/v2.0/indexers/[indexer]/results`

Jackett-compatible API for Lampa, Sonarr, Radarr, etc.
`status:healthy`, `all`, `jacred` and `jacorange` mean all trackers; otherwise
the path segment filters by tracker.

| Parameter | Aliases | Description |
|-----------|---------|-------------|
| `query` | `q`, `Query` | Search query or ID (`tt…`, `kp…`, `tmdb…`) |
| `title` | — | Title for exact card search |
| `title_original` | — | Original title |
| `year` | — | Release year |
| `is_serial` | — | `1` movie, `2` series, `3` tvshow, `4` doc, `5` anime, `-1` any |
| `Category[]` | `cat`, `category`, `categories` | Newznab categories (`2000`, `5000`, `5070`, …) |
| `Tracker[]` | `Tracker`, `tracker`, `trackerName` | Filter by one or more trackers |
| `season` / `ep` | `episode` | Season/episode post-filter |
| `imdbid` | `imdb_id`, `imdbId` | IMDb ID (resolved to titles) |
| `apikey` | `apiKey`, `X-Api-Key`, `Bearer` | API key (if configured) |

```bash
curl "http://127.0.0.1:9117/api/v2.0/indexers/jacorange/results?q=Dune&year=2021"
```

Response: `{ "Results": [...], "jacred": true }`

### `GET /torznab/api`

Torznab XML, for Sonarr, Radarr and Prowlarr. The same handler serves three
paths, so use whichever your client expects:

```
/torznab/api                                        # plain Torznab
/api/v2.0/indexers/<tracker>/results/torznab/api    # Jackett spelling
/api/v1/indexer/<id>/newznab                        # Prowlarr Generic Torznab
```

| Parameter | Description |
|-----------|-------------|
| `t` | `caps`, `search`, `tvsearch`/`tv`, `movie`/`moviesearch`, `indexers` |
| `q` | Search query (`query`/`Query` also accepted) |
| `title`, `title_original`, `year`, `is_serial` | Lampa/JacRed card search |
| `cat` / `Category[]` / `categories` | Newznab categories (`2000`, `5000`, `5070`, …) |
| `Tracker[]` / `Tracker` / `tracker` | Tracker filter |
| `imdbid` / `imdb_id` / `imdbId` | IMDb ID (resolved to a title); `tvdbid`/`rid` are not resolved |
| `season` / `ep` / `episode` | Season/episode post-filter |
| `limit` / `offset` | Page the results; default 100, max 1000 |
| `apikey` | Passed through to the search; `apikey=rus` filters to Russian audio |

`<tracker>` filters by tracker — `all`, `status:healthy`, `jacorange` or empty
mean every tracker. A request with no `q`, `title`, `title_original` or
`imdbid` answers an empty feed rather than running a wildcard query, which is
what a client's "Test" button sends. Built-in ffprobe subtitle languages are
emitted as `<torznab:attr name="subs" value="…"/>` with English names
(`Russian`, `English`, `Ukrainian`, …).

`<link>` and the enclosure are the **magnet**: every record here is a magnet and
this server has no `.torrent` to serve. `guid` is the infohash where there is
one, so a client does not re-grab a row it already has.

With `torznab.enrichTitles: true` (the default) the XML title carries the
record's voices as `Title | [voice1 voice2].rus`. Sonarr and Radarr match on the
title, and for a Russian release the dub is most of what distinguishes two
otherwise identical rows. Set `torznab.enable: false` to turn the XML endpoints
off; the Jackett JSON endpoint above is separate and always available.

```bash
curl "http://127.0.0.1:9117/torznab/api?t=caps"
curl --get --data-urlencode "q=The Gilded Age" --data "t=tvsearch" \
  "http://127.0.0.1:9117/api/v2.0/indexers/all/results/torznab/api"
```

### `GET /api/v1/indexer`, `/api/v1/indexer/{id}`, `/api/v1/search`

Prowlarr's own REST API, for clients that treat JacOrange as a backend rather than
a feed. One aggregated indexer with `id=1`; any other id is `404`. All three
follow `torznab.enable`.

```bash
curl "http://127.0.0.1:9117/api/v1/indexer"
curl --get --data-urlencode "query=The Matrix" --data "type=movie" --data "indexerIds=1" \
  "http://127.0.0.1:9117/api/v1/search"
```

`/api/v1/search` returns Prowlarr release resources: `guid`, `age`, `size`,
`indexerId`, `indexer`, `title`, `publishDate`, `downloadUrl`, `magnetUrl`,
`infoUrl`, `categories`, `protocol`, `infoHash`, `seeders`, `leechers`, plus the
same `ffprobe`/`languages`/`info` extensions the Jackett JSON endpoint carries.
Tokens `{ImdbId:tt…}`, `{TmdbId:…}`, `{Season:N}`, `{Episode:N}` and `{Year:YYYY}`
are parsed, along with `limit`/`offset` and `categories`/`Tracker[]`/`season`/`ep`
filters. `indexerIds=-1` is Usenet and returns an empty array. For a plain Torznab
indexer use `/api/v1/indexer/1/newznab` instead.

### `GET /cron/maintenance/parseallstatus`

How much of each ParseAll sweep is still owed, read off the cycle checkpoints
and task maps on disk — so unlike `/health/background-jobs` it survives a
restart and answers even when nothing is running. `?tracker=kinozal` narrows it.

```json
{"ok":true,"trackers":[{
  "tracker":"kinozal","cycleId":"20261113T142432-523c",
  "startedAt":"2026-11-13T14:24:32Z","mapCount":3990,
  "pages":3990,"done":1,"pending":3989,"percent":0
}]}
```

`pages` is counted from the task map and `mapCount` is what the checkpoint
recorded; a `note` appears if they disagree, which means either the map changed
under the cycle or the count found something that is not a page.

### `GET /stats/meta`

How old the numbers are. Every stats surface is served from a file a timer
rebuilds, and none of them says when it was written — so a stale figure and a
wrong one look identical. Each row names what reads it. Nothing is derived from
the database, so this is safe to poll.

```json
{"now":"...","lastupdatedb":"13.11.2026 16:18","statsRefreshMinutes":90,
 "files":[{"name":"stats.json","exists":true,"ageSeconds":364,"bytes":2,
           "serves":"/stats/torrents, /stats and the stats page"}]}
```

An absent file is a fact rather than an error: a box that has never met a
Cloudflare challenge has no `cf_auto.json`.

### `GET /api/v1.0/conf`

Public discovery endpoint and API key probe (query `apikey`/`apiKey`,
`X-Api-Key` header or `Authorization: Bearer`).

```bash
curl -H "X-Api-Key: $API_KEY" http://127.0.0.1:9117/api/v1.0/conf
# Response: {"jacred":true,"configured":true,"apikey":true,"version":"2.3.x"}
```

`configured` says whether a key is set on the server; `apikey` says whether the
provided key is accepted (or none is required); `version` matches `/version`.

---

## Stats API

With `auth.enable: true`, `/stats/*` requires a panel session. `openstats: false`
disables `stats.json` generation and makes `/stats/torrents` and `/stats/trackers`
return `[]`. This flag does not bypass authentication.

### `GET /stats/db`

PostgreSQL size, record counts and collection time. Cached for one minute.
Use `/stats/db?refresh=1` to force a fresh measurement.

### `GET /stats/refresh`

Refresh `Data/temp/stats.json`

### `GET /stats/torrents`

Returns pre-computed stats from `Data/temp/stats.json` (rebuilt every `timeStatsUpdate` seconds).

| Parameter | Aliases | Default | Description |
|-----------|---------|---------|-------------|
| `trackerName` | — | — | If set: compute on-demand for this tracker |
| `newtoday` | `newToday` | `0` | `1` = only torrents added today |
| `updatedtoday` | `updatedToday` | `0` | `1` = only torrents updated today |
| `limit` | `take` | `200` | Max items to return |

```bash
# Full stats (from cache)
curl "http://127.0.0.1:9117/stats/torrents"

# Today's new torrents from Kinozal
curl "http://127.0.0.1:9117/stats/torrents?trackerName=Kinozal&newtoday=1"
```

### `GET /stats/trackers`

Per-tracker statistics summary.

| Parameter | Default | Description |
|-----------|---------|-------------|
| `newtoday` / `newToday` | `0` | Filter to today's new torrents |
| `updatedtoday` / `updatedToday` | `0` | Filter to today's updated torrents |
| `limit` / `take` | `200` | Max items |

```bash
curl "http://127.0.0.1:9117/stats/trackers"
curl "http://127.0.0.1:9117/stats/trackers?newtoday=1&limit=50"
```

### `GET /stats/trackers/{trackerName}`

Stats for a specific tracker.

```bash
curl "http://127.0.0.1:9117/stats/trackers/Kinozal"
curl "http://127.0.0.1:9117/stats/trackers/Kinozal?newtoday=1"
```

### `GET /stats/trackers/{trackerName}/new`

Torrents added today from the specified tracker.

```bash
curl "http://127.0.0.1:9117/stats/trackers/Kinozal/new?limit=100"
```

### `GET /stats/trackers/{trackerName}/updated`

Torrents updated today from the specified tracker.

```bash
curl "http://127.0.0.1:9117/stats/trackers/Kinozal/updated"
```

---


### `GET /stats/parsers`

Per-parser health for the `/trackers` page: what the config says, how CF
auto-detect is actually routing the domain, whether a session is stored, and the
outcome of the last run of each cron op.

```json
{
  "count": 23,
  "trackers": [
    {
      "name": "rutracker", "host": "https://rutracker.org", "disabled": false,
      "route": "flare", "cfSince": "2026-08-01T19:58:43Z",
      "auth": "session", "authSince": "2026-08-28T09:12:00Z",
      "runs": [
        { "op": "parse", "at": "2026-08-28T10:04:22Z", "seconds": 272.4,
          "http": 200, "status": "ok",
          "fetched": 3008, "added": 33, "updated": 2371, "skipped": 604, "failed": 0 }
      ]
    }
  ]
}
```

`route` is what the request will actually take — `Data/temp/cf_auto.json` is the
authority, `fetchmode` only a hint. `auth` is `none` / `cookie` / `login` /
`session`; cookie **values** are never returned, only whether one exists and
when it was stored.

Runs are recorded by observing the response of every `/cron/<tracker>/<op>` call
and kept in `Data/temp/tracker_runs.json`, so the history survives a restart.

## Sync API

Multi-instance synchronization. Enabled by `opensync: true` in config.

### `GET /sync/conf`

Discovery endpoint — check protocol version.

```json
{ "fbd": true, "spidr": true, "version": 2 }
```

### V2 Protocol

#### `GET /sync/fdb`

List database bucket keys (low-level, for replication).

| Parameter | Default | Description |
|-----------|---------|-------------|
| `key` | — | Substring filter on bucket key (e.g. `matrix`) |
| `limit` / `take` | `20` | Max entries to return |

```bash
curl "http://127.0.0.1:9117/sync/fdb?key=matrix&limit=5"
```

#### `GET /sync/fdb/torrents`

Incremental sync — returns torrents modified after a timestamp.

| Parameter | Aliases | Required | Description |
|-----------|---------|----------|-------------|
| `time` | `fileTime` | **Yes** | Return only buckets with fileTime > this value (Windows FILETIME format) |
| `start` | `startTime` | No | Return only torrents with updateTime > this value |
| `spidr` | — | No | `true` = return only url/sid/pir metadata (lighter payload) |
| `take` | `limit` | No | Batch size (default 2000) |

```bash
# Initial sync (time=0 = get everything)
curl "http://127.0.0.1:9117/sync/fdb/torrents?time=0&take=2000"

# Incremental sync using fileTime from previous response
curl "http://127.0.0.1:9117/sync/fdb/torrents?time=133476543210000000"

# Spider mode (metadata only, faster)
curl "http://127.0.0.1:9117/sync/fdb/torrents?time=0&spidr=true"
```

**Response:**

```json
{
  "nextread": true,
  "countread": 2000,
  "take": 2000,
  "collections": [
    {
      "Key": "матрица:the matrix",
      "Value": {
        "time": "2024-01-15 10:30:45",
        "fileTime": 133476543210000000,
        "torrents": {
          "https://kinozal.guru/details.php?id=123": { ... }
        }
      }
    }
  ]
}
```

When `nextread: true`, call again with the last received `fileTime` to get more data.

### V1 Protocol (Legacy)

Enabled with `opensync_v1: true`.

#### `GET /sync/torrents`

| Parameter | Aliases | Required | Description |
|-----------|---------|----------|-------------|
| `time` | `fileTime` | **Yes** | Timestamp filter |
| `trackerName` | `tracker` | No | Filter by tracker |
| `take` | `limit` | No | Batch size (default 2000) |

```bash
curl "http://127.0.0.1:9117/sync/torrents?time=0&trackerName=Kinozal"
```

Response: flat array of `{ "key": "name:originalname", "value": {...} }`

### `GET /sync/tracks`, `GET /sync/tracks/check`

Both are registered and both deliberately answer **404**. They were meant to let
a downstream instance pull ffprobe data on its own, which turned out to be
unnecessary: `/sync/fdb/torrents` already carries the `ffprobe` field, filled by
`enrichTorrentWithTracks` as the payload is built, so a consumer gets the track
data with the records and has nothing to fetch separately. The routes stay so
that an older client calling them gets a clean 404 rather than falling through
to the search page.

---

## Database Admin Endpoints

### `GET /jsondb/save`

Compatibility endpoint for old clients. PostgreSQL writes are already durable, so
there is no separate flush; the handler answers `"ok"` (or `"work"`/`"syncapi"`
for its legacy guards).

---

## Dev/Maintenance Endpoints

Use an administrator session, `devkey` or `apikey` regardless of IP. Local/private
requests without credentials require `allow_unauthenticated_local: true`.

### Data Integrity

#### `GET /dev/findcorrupt`

Scans all buckets for corrupted entries.

| Parameter | Aliases | Default | Description |
|-----------|---------|---------|-------------|
| `sampleSize` | `sample`, `limit` | `20` | Max examples per issue type |

```bash
curl "http://127.0.0.1:9117/dev/findcorrupt"
curl "http://127.0.0.1:9117/dev/findcorrupt?sampleSize=50"
```

**Response:**
```json
{
  "ok": true,
  "totalFdbKeys": 12500,
  "totalTorrents": 480000,
  "corrupt": {
    "nullValue":           { "count": 0, "sample": [] },
    "missingName":         { "count": 12, "sample": [...] },
    "missingOriginalname": { "count": 3, "sample": [...] },
    "missingTrackerName":  { "count": 0, "sample": [] }
  }
}
```

#### `GET /dev/restorebucket`

Snapshot restore is no longer supported. The route stays registered and answers
**410 Gone** with an explicit error; PostgreSQL backups are made with `pg_dump`
/ `pg_basebackup`.

#### `GET /dev/removeNullValues`

Deletes entries where torrent value is `null`.

```bash
curl "http://127.0.0.1:9117/dev/removeNullValues"
# Response: { "ok": true, "removed": 5, "files": 3 }
```

#### `GET /dev/findDuplicateKeys`

Finds bucket keys where name == originalname (potential duplicates).

| Parameter | Aliases | Default | Description |
|-----------|---------|---------|-------------|
| `tracker` | `trackerName` | — | Filter: only keys containing this tracker's torrents |
| `excludeNumeric` | — | `true` | Exclude purely numeric keys |

```bash
curl "http://127.0.0.1:9117/dev/findDuplicateKeys"
curl "http://127.0.0.1:9117/dev/findDuplicateKeys?tracker=Kinozal&excludeNumeric=false"
```

#### `GET /dev/findEmptySearchFields`

Finds torrents with empty `_sn` (search name) or `_so` (search original) fields.

| Parameter | Aliases | Default | Description |
|-----------|---------|---------|-------------|
| `sampleSize` | `sample`, `limit` | `20` | Max examples per category |

```bash
curl "http://127.0.0.1:9117/dev/findEmptySearchFields"
```

### Data Updates

#### `GET /dev/updateDetails`

Recomputes `quality`, `videotype`, `voices`, `languages`, `seasons` for all stored torrents.

```bash
curl "http://127.0.0.1:9117/dev/updateDetails"
```

#### `GET /dev/updateSearchName`

Update search fields for a specific bucket.

| Parameter | Required | Description |
|-----------|----------|-------------|
| `bucket` | Yes | Bucket key in format `name:originalname` |
| `fieldName` | No | Field to update |
| `value` | No | New value |

```bash
curl "http://127.0.0.1:9117/dev/updateSearchName?bucket=матрица:the+matrix&fieldName=_sn&value=матрица"
```

#### `GET /dev/updateSize`

Update torrent size in a bucket.

| Parameter | Required | Description |
|-----------|----------|-------------|
| `bucket` | Yes | Bucket key |
| `value` | Yes | Size with suffix: `500MB`, `14.7GB`, `1.2TB`, or bytes |

```bash
curl "http://127.0.0.1:9117/dev/updateSize?bucket=матрица:the+matrix&value=14.7GB"
```

#### `GET /dev/resetCheckTime`

Resets `checkTime` to yesterday for all torrents (forces re-check on next parse).

```bash
curl "http://127.0.0.1:9117/dev/resetCheckTime"
```

### Tracker-Specific Fixes

#### `GET /dev/fixKnabenNames`

Normalizes Knaben torrent names/years/titles and migrates to correct bucket keys.

```bash
curl "http://127.0.0.1:9117/dev/fixKnabenNames"
```

#### `GET /dev/fixBitruNames`

Cleans Bitru torrent titles (strips quality tags, codec info, release groups).

```bash
curl "http://127.0.0.1:9117/dev/fixBitruNames"
```

#### `GET /dev/fixEmptySearchFields`

Auto-populates empty `_sn`/`_so` search fields and migrates torrents to correct buckets.

```bash
curl "http://127.0.0.1:9117/dev/fixEmptySearchFields"
```

#### `GET /dev/migrateAnilibertyUrls`

Appends `?hash=<btih>` to Aniliberty URLs using magnet link hashes.

```bash
curl "http://127.0.0.1:9117/dev/migrateAnilibertyUrls"
```

#### `GET /dev/migrateViruseprojectUrls`

The Viruseproject counterpart of the Aniliberty migration above — rewrites
stored Viruseproject URLs to the current form.

```bash
curl "http://127.0.0.1:9117/dev/migrateViruseprojectUrls"
```

#### `GET /dev/removeDuplicateAniliberty`

Deduplicates Aniliberty torrents by magnet hash, keeping the most recent.

```bash
curl "http://127.0.0.1:9117/dev/removeDuplicateAniliberty"
```

#### `GET /dev/fixAnimelayerDuplicates`

Normalizes http→https for Animelayer URLs and removes duplicates by hex ID.

```bash
curl "http://127.0.0.1:9117/dev/fixAnimelayerDuplicates"
```

#### `GET /dev/fixKinozalUrls`

Normalizes http→https for Kinozal URLs and removes duplicates by `id=NNN`, keeping the most recent.

```bash
curl "http://127.0.0.1:9117/dev/fixKinozalUrls"
```

#### `GET /dev/fixSelezenUrls`

Normalizes Selezen host (old hosts like `open.selezen.org` → configured `Selezen.Host`) and removes duplicates by numeric item ID, keeping the most recent.

```bash
curl "http://127.0.0.1:9117/dev/fixSelezenUrls"
```

### Diagnostics

#### `GET /dev/testfetch`

Fetches a tracker's front page through the normal fetcher and reports what came
back — status, body size, whether a CloudFlare challenge was detected, and how
long it took. Useful for separating "the site is blocking us" from "the parser's
markup expectations are wrong" without running a parse.

| Parameter | Default | Description |
|-----------|---------|-------------|
| `tracker` | — | Required: `megapeer`, `bitru` or `torrentby` |
| `nocookie` | `false` | Send no cookie, to see whether the IP itself is blocked |
| `ua` | Chrome 146 | Override the User-Agent |

```bash
curl "http://127.0.0.1:9117/dev/testfetch?tracker=bitru"
curl "http://127.0.0.1:9117/dev/testfetch?tracker=bitru&nocookie=true"
```

The cookie is reported as a 30-character preview only, never in full.

Only those four trackers are wired up — it was written while debugging them and
never generalised. For everything else, `/stats/parsers` (behind
[`/trackers`](#web-ui)) shows the route and session state, and the per-tracker
log in `Data/log/<tracker>.log` carries the fetch outcomes.

### Bucket Management

#### `GET /dev/removeBucket`

Delete an entire bucket (all torrents under a key).

| Parameter | Required | Description |
|-----------|----------|-------------|
| `key` | Yes | Bucket key in format `name:originalname` |
| `migrateName` | No | If set: move torrents to this new name instead of deleting |
| `migrateOriginalname` | No | New originalname for migration target |

```bash
# Delete bucket
curl "http://127.0.0.1:9117/dev/removeBucket?key=матрица:the+matrix"

# Rename/migrate bucket to new key
curl "http://127.0.0.1:9117/dev/removeBucket?key=матрица:the+matrix&migrateName=the+matrix&migrateOriginalname=the+matrix"
```

---

## Web UI

The UI assets (HTML, icons, manifest) are embedded into the binary at build time via `//go:embed all:wwwroot` in `server/embed.go` — no external `wwwroot/` directory is required at runtime. If a `wwwroot/` directory exists alongside the binary, individual files in it override the embedded copy (handy for live-editing during development).

| Path | Purpose |
|------|---------|
| `/` | `index.html` — torrent search (Kinopoisk / IMDB / title), filters, magnet links, TorrServer launcher |
| `/stats` | Database size, record counts and per-tracker statistics. Click a column header to sort |
| `/docs` | Embedded documentation: list at `/api/v1.0/docs`, article at `/api/v1.0/docs/database` |
| `/settings` | Global settings for search, scheduling, connections, storage, P2P, access and maintenance |
| `/trackers` | All 26 parsers: last run, route details, authorization, manual runs and individual settings via the gear icon |
| `/schedule` | `schedule.html` — editor for the `crontab` file, with a run button per rule (see [Cron Examples](#cron-examples)) |
| `/opensearch.xml` | OpenSearch description, so the browser can search this instance from its address bar |
| `/login` | `login.html` — the login and forced password change form (see [Panel Account](#panel-account-login)) |

With `auth.enable: true` (default), the panel, docs and `/admin/*` require an
administrator session even on localhost. With login disabled, `/admin/*` is
restricted to local/private addresses. The `curl` examples below assume a
session cookie supplied with `-b "$COOKIE_FILE"`.

Use `/settings` for global options and `/trackers` for individual parsers.
`GET /admin/tracker-settings?name=kinozal` reads a parser's settings;
`POST /admin/tracker-settings` saves changes to one parser.

### `GET /admin/config`

Returns the current in-memory config as JSON.

### `POST /admin/config`

Accepts a full config JSON body, overlays it on top of the current config, writes `init.yaml` (atomic temp-file + rename), then reloads.

```bash
# Example: dump current config
curl -s "http://127.0.0.1:9117/admin/config" > current.json

# Example: tweak and push back
jq '.log = true' current.json | curl -X POST -H 'Content-Type: application/json' \
  --data-binary @- "http://127.0.0.1:9117/admin/config"
```

Responses: `{"ok": true}` on success, `{"ok": false, "error": "..."}` on failure. The JSON writer normalizes to the structure `init.yaml` parser expects — existing comments in `init.yaml` are lost on save (the file is regenerated from the config struct).

### `GET /admin/backup`, `POST /admin/backup/restore`

Exports and restores the settings and state — the half of an installation that
nothing can re-derive. Reachable from **Settings → Бэкап
настроек**.

The archive is a `tar.gz` of kilobytes holding `init.yaml`, the scheduler file
*with its comments*, `Data/temp/cf_auto.json`, `tracker_runs.json`, the
`*_taskParse.json` page maps and the `*_parseAllCycle.json` cursors, plus a
`MANIFEST.json`. `stats.json` is deliberately left out — it is derived from the
database and rebuilt on a timer, so a restored stale copy would only mislead the
stats page.

**The database is deliberately not in it.** PostgreSQL is backed up with
`pg_dump` / `pg_basebackup`; the records can also be rebuilt by parsers, while
nothing puts `init.yaml` back — the hosts, hand-tuned `parseDelay` values and
the crontab's measured timings live only there.

```bash
# Settings and state, no credentials
curl -s -o jacorange-settings.tar.gz "http://127.0.0.1:9117/admin/backup"

# Including tracker passwords and live sessions
curl -s -o secrets.tar.gz "http://127.0.0.1:9117/admin/backup?credentials=1"

# Restore (raw body or a multipart file field, both work)
curl -s -X POST --data-binary @jacorange-settings.tar.gz \
  "http://127.0.0.1:9117/admin/backup/restore"
```

**Credentials are opt-in and off by default.** `init.yaml` holds tracker
passwords in clear text and `Data/cookie/` holds live sessions — a `cf_clearance`
is a replayable credential, which is why this codebase refuses to log one. An
archive in a downloads folder is a worse place for them than a log, so the
default export carries none, records that in its manifest, and the full export
is named `jacorange-settings-secrets-*.tar.gz` so the two are not mixed up.

Restoring a **credential-free** archive onto a working instance keeps the live
passwords and cookies in place; without that, yesterday's settings would log
every tracker out and the next run would be a wall of `work_login`. An archive
that *does* carry credentials is the authority for them.

Four things the restore refuses or protects, each for a reason that has already
bitten something here:

- **Member names are whitelisted, never cleaned and reused.** An uploaded archive
  is attacker-supplied; `../../etc/passwd` is rejected rather than sanitised.
- **Validation happens before any write.** `init.yaml` has to load through the
  same parser startup uses, and the schedule through the same one the scheduler
  uses.
- **A schedule with no runnable job is refused.** A line the parser does not
  recognise is kept as *prose* — that is what preserves the measured-timing
  comments — so a crontab whose job lines were all mistyped would write cleanly
  and schedule nothing, silently.
- **Writes are temp+rename, and the replaced file is kept** beside it as
  `<name>.before-restore`.

The response is a per-file report, and it answers **HTTP 500** if any member
could not be written, so a partial restore is not mistaken for a complete one.

### `GET /admin/cf-domains`

Returns the auto-detected CloudFlare domain registry — domains that returned a CF challenge during a standard fetch and were promoted to flaresolverr routing automatically.

```bash
curl -s "http://127.0.0.1:9117/admin/cf-domains"
```

```json
{
  "ok": true,
  "count": 2,
  "domains": [
    {"domain": "megapeer.vip", "detected": "2026-04-30T12:34:56Z", "ageHours": 21},
    {"domain": "bitru.org",    "detected": "2026-05-01T08:10:00Z", "ageHours": 2}
  ]
}
```

### `DELETE /admin/cf-domains`

Clears one entry (when `?domain=` is supplied) or the whole registry (when omitted). Useful when a site stops using CloudFlare. Returns `{"ok": true, "removed": N}`.

```bash
# Clear a single domain
curl -X DELETE "http://127.0.0.1:9117/admin/cf-domains?domain=megapeer.vip"
# Clear all
curl -X DELETE "http://127.0.0.1:9117/admin/cf-domains"
```


### UI assets

The pages have no runtime dependency on the network. Tailwind is compiled ahead
of time into `server/wwwroot/assets/app.css`, Inter is self-hosted from
`assets/fonts/` (cyrillic + latin subsets, 67 KB), and the handful of icons that
used to come from Font Awesome are inline SVG. Previously all three pulled
Tailwind from `cdn.tailwindcss.com` — a compiler that rebuilt the stylesheet in
the browser on every open — so the admin UI of a self-hosted service came up
unstyled whenever the box had no internet or those hosts were blocked.

`assets/app.js` holds the shared shell: the theme (one `dark` class on `<html>`,
stored in `localStorage`) and the navigation rendered into
`<header id="appHeader" data-page="...">` on every page — a side panel on a
desktop, a bottom bar on a phone. It also carries a badge with the number of
parsers needing attention and a footer showing service health, version and the
last database update.

Regenerate the stylesheet after adding or removing a Tailwind class anywhere
under `server/wwwroot/`:

```bash
./build_css.sh          # needs the tailwindcss v3 CLI, or npx
```

This is **not** part of the release build — `go build ./cmd` and `build_all.sh`
stay sufficient, because `app.css` is committed like any other asset. Sources
live in `web/` (`app.src.css`, `tailwind.config.js`).

## Config Hot-Reload

JacOrange watches `init.yaml` with `fsnotify`, falling back to polling every
10 seconds. Access keys, tracker configuration, live search, P2P, updates and
the `scheduler` switch apply at runtime.

**Restart the process** after changing `listenip`, `listenport`, `postgres.dsn`,
`postgres.max_conns`, `schedulerfile`, `flaresolverr` service settings, `tracks`,
`memlimit` or `gcpercent`. Editing the schedule itself needs no restart.

## Search Result Caching

With `livesearch` off, `/api/v1.0/torrents`, Jackett JSON, Torznab and Prowlarr
search responses are cached in memory for five minutes (`X-Cache: HIT`).
Live search bypasses this cache. `cache_seconds` limits repeated tracker
lookups, not reads from the index.

## Parser Logging

Two-level logging control:
1. **Global gate:** `logParsers: true` must be set to enable any parser logging
2. **Per-tracker:** each tracker's `log: true` enables logging for that specific tracker

Both must be `true` for logs to be written. Log files are stored in `Data/log/{tracker}.log`.

---

## Cron Examples

Scheduling is driven by the `crontab` file at the repo root. Two ways to run it:

**System cron.** Pass `X-Dev-Key` or `X-Api-Key` to `curl` from the job
environment. Without a key the default configuration returns `401` even
on localhost.

**Built-in scheduler authentication.** For `127.0.0.1:<listenport>` it adds
`devkey` or, if empty, `apikey`. Configure one of these keys. A key already
present in the URL is preserved.

**In-process scheduler** (opt-in). Set `scheduler: true` in `init.yaml` and the
binary runs the very same file itself — no system cron, no shell. Then remove
the system crontab entry: with both enabled every job runs twice. The flag is
read on every tick, so turning it on or off takes effect within a minute rather
than at the next restart.

**Editing it from the browser.** `/schedule` shows the file as a list of rules —
schedule, URL, next run — with a run button per rule and a toggle that comments
a rule out rather than deleting it. Comments in the file are shown in place and
preserved on save, so the notes recording why each tracker is polled the way it
is survive editing. A rule the scheduler could not parse is refused on save
rather than accepted and skipped. The page works whether or not the scheduler is
running, since the file has to be set up before it is turned on.

```yaml
scheduler: true
schedulerfile: "crontab"   # the same file system cron would read
```

Jobs are fired as plain loopback `GET`s against the process's own listener, so a
scheduled run is indistinguishable from a `curl` you type yourself — including
the middleware that builds the parser health on `/trackers`. Only
`curl -s "<url>"` lines are accepted and nothing is passed to a shell, so the
file cannot be used to make the process run commands; anything else is logged
and skipped. Full five-field cron syntax is supported, the file is re-read when
it changes (no restart), and a job whose previous run is still in flight is
skipped rather than piled on — `parsealltask` is scheduled every few minutes
while a full sweep can take hours.

`GET /admin/scheduler` reports what is loaded, with per-job run and skip counts.

Built-in scheduler example (same format as [crontab](crontab)):

```cron
# Lightweight daily update — latest pages only
5  6 * * *  root  curl -s "http://127.0.0.1:9117/cron/kinozal/parselatest?pages=3" >/dev/null
10 6 * * *  root  curl -s "http://127.0.0.1:9117/cron/rutracker/parselatest?pages=3" >/dev/null
15 6 * * *  root  curl -s "http://127.0.0.1:9117/cron/nnmclub/parselatest?pages=3" >/dev/null
20 6 * * *  root  curl -s "http://127.0.0.1:9117/cron/torrentby/parselatest?pages=3" >/dev/null

# Anime trackers — multiple pages
30 6 * * *  root  curl -s "http://127.0.0.1:9117/cron/animelayer/parse?maxpage=3" >/dev/null
35 6 * * *  root  curl -s "http://127.0.0.1:9117/cron/anidub/parse?parseFrom=1&parseTo=3" >/dev/null
40 6 * * *  root  curl -s "http://127.0.0.1:9117/cron/anistar/parse?limit_page=3" >/dev/null
45 6 * * *  root  curl -s "http://127.0.0.1:9117/cron/anifilm/parse" >/dev/null

# Weekly full re-parse (task-based trackers)
0  2 * * 0  root  curl -s "http://127.0.0.1:9117/cron/kinozal/updatetasksparse" >/dev/null
30 2 * * 0  root  curl -s "http://127.0.0.1:9117/cron/kinozal/parsealltask" >/dev/null
```

---

## Debug and Profiling

Go profiling and the additional `/debug/*` handlers follow the same access
rules as `/dev/*`: an administrator session, `devkey` or `apikey`.

| Endpoint | Purpose |
|----------|---------|
| `/debug/pprof/` | pprof index — heap, goroutine, allocs, block, mutex profiles |
| `/debug/pprof/profile` | 30 s CPU profile (`?seconds=N` to change) |
| `/debug/pprof/trace` | Execution trace |
| `/debug/pprof/cmdline`, `/debug/pprof/symbol` | Command line, symbol lookup |
| `/debug/memstats` | `runtime.MemStats` as JSON |
| `/debug/freeosmem` | Calls `debug.FreeOSMemory()` and returns memory before/after |

```bash
# Where is the heap going?
go tool pprof "http://127.0.0.1:9117/debug/pprof/heap"

# Goroutine dump, readable in a browser
curl "http://127.0.0.1:9117/debug/pprof/goroutine?debug=1"

# Hand pages back to the OS after a big sweep
curl "http://127.0.0.1:9117/debug/freeosmem"
```

`/debug/freeosmem` is worth knowing on a small VPS: Go keeps freed heap mapped
for reuse, so RSS stays high after a full parse even though the heap is mostly
empty. It is a diagnostic convenience, not something to call on a schedule —
`memlimit` and `gcpercent` are the real controls.

---

## Data Directory

Torrents live in PostgreSQL; the local `Data/` directory holds runtime state:

```
Data/
  p2p/                       # P2P node state and keys
  cookie/
    <domain>.json            # Per-domain session: login cookie + flare cookie/UA
  temp/
    stats.json               # Pre-computed stats cache
    cf_auto.json             # Domains promoted to flaresolverr by auto-detect (30-day TTL)
    tracker_runs.json        # Last run per tracker per op, behind /trackers
    <tracker>_taskParse.json # Page map for parsealltask
    <tracker>_parseAllCycle.json # Which sweep cycle each page belongs to
  log/
    YYYY-MM-DD.log           # Application log (when log: true)
    kinozal.log              # Per-tracker add/update/skip/fail logs
  {tracker}_tasks.json       # Task state for incremental parsers
```

Database backups are standard PostgreSQL backups (`pg_dump` / `pg_basebackup`).
`/admin/backup` exports settings and local state only.

### Torrent Object Fields

| Field | Type | Description |
|-------|------|-------------|
| `url` | string | Tracker page URL (primary key within bucket) |
| `title` | string | Full torrent title as shown on tracker |
| `name` | string | Normalized Russian/English name |
| `originalname` | string | Original (usually English) name |
| `trackerName` | string | Source tracker name |
| `relased` | int | Release year |
| `size` | int64 | Size in bytes |
| `sizeName` | string | Human-readable size (e.g. `14.0 GB`) |
| `sid` | int | Seeders |
| `pir` | int | Peers/leechers |
| `magnet` | string | Magnet link |
| `btih` | string | Info hash |
| `quality` | int | `480`, `720`, `1080`, `2160` |
| `videotype` | string | `sdr`, `hdr` |
| `voices` | string | Dubbing studios |
| `languages` | string | `rus`, `ukr` |
| `seasons` | string | Season list, e.g. `1-5` or `1,3,7` |
| `types` | []string | Content type tags |
| `createTime` | string | First seen timestamp |
| `updateTime` | string | Last updated timestamp |
| `checkTime` | string | Last checked/parsed timestamp |
| `_sn` | string | Search-normalized name |
| `_so` | string | Search-normalized original name |

---

## Utility Endpoints

```
GET /health          → {"status": "OK"}
GET /health/background-jobs → cron ops running right now, with progress
GET /stats/meta      → how old the stats files are
GET /version         → {"version": "...", "gitSha": "...", "gitBranch": "...", "buildDate": "..."}
GET /lastupdatedb    → last database write timestamp
GET /                → index.html (if web: true)
GET /stats           → stats.html (if web: true)
GET /settings        → settings.html (if web: true)
```

### `GET /health/background-jobs`

What a cron op is doing **right now**. `/trackers` reports the last *finished*
run; a sweep in flight reports nothing, and a parser answering
`{"status":"work"}` only says that something holds its run flag.

```json
{"jobs":[{
  "id": "kinozal:parsealltask", "tracker": "kinozal", "job": "parsealltask",
  "startedAtUtc": "2026-11-13T13:14:22Z", "elapsedSeconds": 40,
  "pagesCompleted": 17, "pagesTotal": 3990, "percent": 0,
  "idleSeconds": 2, "stallsAtUtc": "2026-11-13T13:59:53Z",
  "summary": "17/3990 pages · 0% · elapsed 40s"
}]}
```

`pagesCompleted`/`pagesTotal` are listing pages of the current ParseAll cycle,
not torrents. `stallsAtUtc` is when the watchdog would cancel the job if no page
were attempted before then; it moves forward with every page. `deadlineUtc`
appears instead for ops bounded by a wall clock.

The list lives in process memory, so it is empty after a restart until something
starts again. What is still owed on disk is a different question and survives a
restart — that is the cycle checkpoint in `Data/temp/<tracker>_parseAllCycle.json`.

**Watchdog.** A `parsealltask` or `parselatest` that attempts no page for 45
minutes is cancelled; `updatetasksparse` is bounded at 30 minutes of wall clock.
A failing page still counts as activity — the cycle's failure budget settles it
after three attempts — so a tracker refusing every request still walks its map
to the end. `parse` is deliberately unguarded: a legitimate one can run for
minutes or for hours depending on whether the Cloudflare cookie replay works,
and it offers no progress signal to judge it by. A cancelled run is recorded on
`/trackers` as `canceled` with the reason named.

### Offline integrity check

The old offline `jacorange maintain` command is gone. For PostgreSQL use
standard tools such as `pg_dump` and `psql` to back up, check and restore data.

---

## Releases (CI)

GitHub Actions ([release.yml](.github/workflows/release.yml)) starts a release
automatically when a tag matching `X.Y.Z` or `vX.Y.Z` is pushed:

```bash
git tag -a v1.2.3 -m "release 1.2.3"
git push origin v1.2.3
```

Nothing runs on ordinary branch pushes or pull requests. The job verifies
`go.mod`/`go.sum` are tidy, runs `go vet` and `go test`, cross-compiles every
target via `build_all.sh`, then publishes a release containing each binary,
`checksums.txt` and `init.yaml.example`.

A run can also be started by hand from the Actions tab, or with:

```bash
gh workflow run release.yml -f tag=1.2.3
```

The tag is a required input because on a manual dispatch `github.ref_name` is
the branch the run was started from, not a tag — without it the job would build
branch HEAD and publish a release named `main`. The workflow checks the value
really is an existing tag before building. Re-running a tag that already has a
release replaces its assets instead of failing.

Notes:

- The version baked into `/version` comes from `git describe --tags`, so the
  checkout uses `fetch-depth: 0`.
- CI builds with `GOWORK=off` against the dependency versions pinned in
  `go.mod`. Local module overrides belong in `go.work`, which is gitignored —
  see the comment at the top of that file.
- `build_all.sh` skips `go mod tidy` when `CI` is set, so a tagged build can
  never resolve a different dependency graph than the one that was tagged.
- The release archive bundles only `init.yaml.example`. `init.yaml` is a live
  deployment file holding tracker credentials and must not be published.
- Do not run `go get -u` on this module. `anacrolix/torrent v1.61.0` (the newest
  release) requires `anacrolix/missinggo/v2 v2.10.0`, the last version built on
  `RoaringBitmap/roaring` v1; missinggo v2.11.0 moved to `roaring/v2` and
  torrent then fails to compile *inside its own source*, with no newer torrent
  to upgrade to. `go mod tidy` never causes this — a blanket upgrade does.
  Recover with `git checkout go.mod go.sum`, then `go get` the single module
  you actually wanted.
