# Project Plan: Federated Bookmark Sharing Tool

A minimal, self-hosted, single-binary bookmark sharing service built in **Go** with an embedded **Svelte** SPA, **SQLite** storage, **Pocket ID (OIDC)** authentication, lightweight **ActivityPub** federation, and a **Firefox WebExtension** for capture.

---

## Core Principles & Constraints

* **OpenAPI-led (contract-first):** Define and maintain a single `openapi.yaml` specification as the source of truth for the REST API. Drive Go server interfaces/types and TypeScript SPA client types directly from the spec before implementing handlers or UI views.
* **Single static binary:** `CGO_ENABLED=0` Go binary with the Svelte SPA compiled into it via `//go:embed all:dist`.
* **Zero platform lock-in:** Plain SQLite database (`modernc.org/sqlite`), standard Web APIs, RSS/Atom feed, and ActivityPub.
* **Single auth model:** Pocket ID OIDC (Authorization Code + PKCE) issuing an `HttpOnly` session cookie reused by both the Svelte SPA and the Firefox extension (`credentials: "include"`).
* **Immutable identity:** Key user ownership strictly on the OIDC `sub` claim, never email or username.
* **Minimal schema:** One flat table in Phase 1; avoid premature normalization until Phase 2.

---

## Database Schema (SQLite)

### Current shape

Schema changes run as numbered migrations tracked by SQLite's `user_version`.
Three have shipped, so this is what a deployed instance actually holds:

```sql
-- migration 1
CREATE TABLE bookmarks (
    id         TEXT PRIMARY KEY,           -- First 12 chars of SHA-256(url)
    url        TEXT NOT NULL UNIQUE,       -- Prevents duplicate entries
    metadata   TEXT NOT NULL DEFAULT '{}', -- JSON: title, description, author,
                                           -- published, screenshot_path
    created_at TEXT NOT NULL,              -- ISO-8601 UTC: when it was bookmarked
    notes      TEXT NOT NULL DEFAULT ''    -- migration 2: promoted out of the JSON
);

-- migration 2
CREATE TABLE bookmark_tags (
    bookmark_id TEXT NOT NULL REFERENCES bookmarks (id) ON DELETE CASCADE,
    tag         TEXT NOT NULL,
    PRIMARY KEY (bookmark_id, tag)
);

-- migration 3
CREATE TABLE bookmark_content (
    bookmark_id TEXT PRIMARY KEY REFERENCES bookmarks (id) ON DELETE CASCADE,
    text        TEXT NOT NULL,              -- Extracted article body, plain text
    fetched_at  TEXT NOT NULL               -- ISO-8601 UTC
);
```

Two dates, deliberately distinct: `created_at` is when the link was added here,
`metadata.published` is when the linked page says it was published. The RSS
feed's `pubDate` is `created_at`, because an item in this feed is "this was
bookmarked".

Migration 5 added federation, as planned:

```sql
-- migration 5
CREATE TABLE ap_keys (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    private_pem TEXT NOT NULL,             -- RSA-2048, generated on first boot
    public_pem  TEXT NOT NULL
);

CREATE TABLE ap_followers (
    actor_id     TEXT PRIMARY KEY,         -- e.g. https://mastodon.social/users/friend
    inbox_url    TEXT NOT NULL,
    shared_inbox TEXT,
    created_at   TEXT NOT NULL
);
```

No delivery queue table: broadcasts are fire-and-forget, so there is nothing
pending to persist. See Phase 3 below.

---

## Phase 1: MVP (Contract, Core Service, Auth & Svelte SPA)

**Goal:** Define the OpenAPI contract, save bookmarks via the web UI or API, fetch metadata/screenshots, browse them in a clean SPA, and share via RSS.

**Status: built.** Code lives in `src/server` (Go) and `src/ui` (Svelte), with
`openapi.yaml` at the root as the source of truth for both. Deploys to Fly.io
from a `scratch` image (not yet deployed: `FLY_API_TOKEN` is still to be set). Three things ended up differing from this plan:

* Sessions are signed with an **Ed25519 key pair** rather than a shared
  `SESSION_SECRET`, and last **12 hours**. Stateless still, so there is no
  server-side revocation; the short lifetime is what bounds a leaked cookie.
* Screenshots are cached to **local disk only** — the S3/Backblaze option below
  was not built.
* `POST /api/bookmarks` **upserts** on the URL hash, so re-saving a URL merges
  into the existing bookmark instead of conflicting.

A `GET /health` endpoint was added for the Fly.io health check. `?q=` search is
left to Phase 2 as planned.

### API Contract (`openapi.yaml`)

* [x] Author `openapi.yaml` covering all Phase 1 endpoints, request/response schemas, pagination, error shapes, and the cookie-based auth security scheme.

* [x] Set up codegen scripts (e.g., `oapi-codegen` / `ogen` for Go server stubs & models, and `openapi-typescript` for the Svelte SPA).
* [x] Serve the spec itself at `GET /api/openapi.yaml` (or embed it for docs/tooling).

### Backend (`Go` + `net/http` + `modernc.org/sqlite`)

* [x] Set up Go project structure with `CGO_ENABLED=0` build and `//go:embed all:dist` SPA fallback.

* [x] Implement SQLite initialization and the `bookmarks` table.
* [x] Implement Pocket ID OIDC authentication (`coreos/go-oidc/v3` + `golang.org/x/oauth2`):
  * `GET /auth/login` (with PKCE + state cookie)
  * `GET /auth/callback` (verify ID token, create `HttpOnly` session cookie keyed on `sub`)
  * `POST /auth/logout`
* [x] Implement `requireAuth` middleware checking the `HttpOnly` session cookie.
* [x] Implement the OpenAPI-defined HTTP API:
  * `GET /api/bookmarks` (paginated list ordered by `created_at DESC`)
  * `POST /api/bookmarks` (upsert by deterministic URL hash, return immediately)
  * `PATCH /api/bookmarks/{id}` (edit title/notes)
  * `DELETE /api/bookmarks/{id}`
  * `GET /feed.xml` (public RSS/Atom feed)
* [x] Async background enrichment on `POST /api/bookmarks`:
  * Extract title, description, author, publication date and article text with
    `go-trafilatura`, reading `<meta>`, OpenGraph and JSON-LD together. Went
    beyond the `<title>` and `og:description` originally planned here; article
    text lands in `bookmark_content` ready for search. Submitted metadata still
    wins over anything extracted. Where a page publishes no description, the
    opening 1000 characters of its article are kept as a separate `excerpt`
    field — not folded into `description`, which is syndicated to RSS and
    federated to ActivityPub.
  * Download each site's favicon and cache it on disk, keyed by host rather
    than by bookmark, so one download serves every bookmark from that site.
    Served at `GET /media/icons/{key}.png` and recorded as
    `metadata.favicon_path`. Not in the original plan; added because a card
    without one reads as a wall of text.
  * Pluggable external screenshot provider (e.g., Thum.io / ScreenshotOne / Firecrawl) via env var; save cached WebP/PNG to local disk and serve at `GET /media/{id}.webp`. (S3-compatible storage not built.)

### Frontend (`Svelte` + `Vite` + `TypeScript`)

* [x] Configure Vite proxy to `http://localhost:8080` for local development.

* [x] Consume generated TypeScript types/client from `openapi.yaml`.
* [x] Build bookmark feed view (card grid/list with screenshot thumbnail, title, domain, description, date).
* [x] Build bookmark management UI (quick-add URL form, edit notes, delete).
* [x] Render notes as Markdown in the card. The API still carries the source;
  the server renders it as well, for the RSS feed and for federated posts,
  which have no client to render for them. See "Notes are Markdown" in the
  README for why there are two renderers and what keeps them in step.
* [x] Add link to `/feed.xml` in the header and `<link rel="alternate" type="application/rss+xml">`.

---

## Phase 2: Tagging & Search

**Goal:** Categorize bookmarks and filter/discover them quickly.

**Status: built.** `notes` was also promoted out of
the `metadata` JSON into its own column at the same time, on the principle that
anything a person types should be queryable and anything fetched on their
behalf can stay in the JSON. Schema changes now run as numbered migrations
tracked by SQLite's `user_version`, and migration 2 backfills existing notes out
of the JSON, so deployed instances upgrade without losing anything.

* [x] Update `openapi.yaml` first (add `tags` field, `?tag=` query param, and `GET /api/tags`) and regenerate Go/TS code. `?q=` waits for search.
* [x] Promote tags to a `bookmark_tags(bookmark_id, tag)` join table, rather than keeping them in the `metadata` JSON. Tags are normalized (lower case, spaces to hyphens), de-duplicated and sorted; deleting a bookmark takes its tags with it by foreign key.
* [x] Update API handlers:
  * `GET /api/bookmarks?tag=<tag>` — one tag for now, not several.
  * `GET /api/tags` (list tags with counts)
  * `PATCH /api/bookmarks/{id}` support for adding/removing tags. `PATCH` replaces the whole set; `POST` adds to it, so re-saving a link cannot wipe tags added by hand.
* [x] Update Svelte SPA with tag chips on bookmark cards, a tag filter bar and inline tag editing. The filter lives in the URL, so a filtered view can be shared and the back button works.
* [~] `GET /tags/{tag}/feed.xml` (per-tag RSS feeds) — **not wanted**, dropped
  from scope. Tags already appear as `<category>` elements in the main feed,
  which is enough for a reader to filter on.
* [x] Update SQLite with an **FTS5** virtual table for instant full-text search
  across URL, title, description, author, notes, tags and the extracted article
  text (`GET /api/bookmarks?q=<query>`). Author and article body were not
  available when this was first written; indexing the body is what makes this
  search the archive's contents rather than just its labels. Ranked by bm25
  weighted per field, with a highlighted snippet on each result. Migration 4
  backfills existing bookmarks.
* [x] Add a search input to the SPA. Searches as you type, keeps `?q=` in the
  URL so a search can be shared and the back button works, and highlights the
  matched words in each card.

---

## Phase 3: ActivityPub Federation

**Goal:** Let friends follow your bookmark stream from Mastodon, GoToSocial, or other Fediverse servers.

**Status: built.** Lives in `src/server/internal/activitypub`. Four things
differ from this plan:

* The actor is a **`Service`**, not a `Person`. Nobody is typing these posts,
  and Mastodon renders a `Service` with a "bot" badge — the right thing to tell
  a reader about an automated stream. Every implementation allows following one.
* **`go-fed/httpsig`** was used rather than either library named below. Note
  that its verifier checks only the signature over the listed headers: it does
  not compare `Digest` to the body, and does not hand back which headers were
  covered. Both are done here, and both are load-bearing — without them a
  signature over the date alone verifies perfectly and protects nothing.
* Delivery is **fire-and-forget**: one attempt per inbox, failures logged, no
  retry and no queue table. `/ap/outbox` and `/feed.xml` are the catch-up path
  for a follower whose server was down.
* The broadcast **waits for enrichment** instead of going out when the bookmark
  is saved, so a post carries a title and a description rather than a bare URL.
  `Update` and `Delete` are sent too, which the plan did not call for:
  retracting matters more than announcing.

`ENRICH_ALLOW_PRIVATE` now governs federation's outbound fetches as well. The
inbox names a key to fetch before anything about the request has been verified,
which makes it the more exposed of the two; the guard moved into
`src/server/internal/safehttp` so both share it.

* [x] Generate and persist an RSA-2048 keypair in `ap_keys` on first boot. Never regenerated once published: remote servers cache it, so rotating it would silently break every signature until each cache expired.
* [x] Implement the 4 core ActivityPub endpoints:
  * `GET /.well-known/webfinger?resource=acct:<user>@<domain>`
  * `GET /ap/actor` (JSON-LD document with `publicKeyPem`, `inbox`, `outbox`)
  * `POST /ap/inbox` (verify incoming HTTP Signatures; handle `Follow` with `Accept` reply and `Undo` Follow). Also handles a departing server's `Delete`, which cannot be verified because its key is already gone, and answers `202` to everything else it is sent rather than making the far server retry.
  * `GET /ap/outbox` (`OrderedCollection` of recent bookmarks as `Create` → `Note`)
  * Added beyond the four: `GET /ap/followers` and `GET /ap/following`, which the actor document advertises and remote servers fetch, and `GET /ap/bookmarks/{id}`, so the object an activity names is actually there.
* [x] Add HTTP Signatures helper for signing outbound `POST` requests. Outbound `GET`s are signed too — Mastodon in authorized-fetch mode will not serve an actor document to an unsigned request, so reading a key needs this instance's own.
* [x] Broadcast new bookmarks asynchronously as `Note` objects (title, link, description, screenshot `attachment`, and hashtags from Phase 2 tags) to each unique `shared_inbox` / `inbox_url` in `ap_followers`.
* [x] Update `openapi.yaml` if exposing federation status/follower count to the SPA, and display `@user@domain` in the UI. `GET /api/federation` carries the handle and the count; the footer shows the handle as a copy button, because a handle has to be pasted into a search box on another server to be any use. The federation endpoints themselves are deliberately **not** in the contract: ActivityPub is specified by the W3C, and restating it would invite the two documents to disagree.
* [~] Who the followers are is deliberately not exposed, by the API or the
  followers collection. A follower's identity is theirs rather than this
  instance's to publish, and nothing in the protocol needs it.

---

## Phase 4: Firefox WebExtension

**Goal:** Seamless, automatic bookmark capture directly from Firefox using the existing browser session cookie.

* [ ] Minimal MV3 extension (`manifest.json`, `background.js`).
* [ ] Align request payloads with `openapi.yaml` (`POST /api/bookmarks`).
* [ ] Include `host_permissions` for `BASE_URL` and send `credentials: "include"` on `fetch()` calls.
* [ ] Allow `moz-extension://` origin in any CSRF/Origin check on the Go backend.
* [ ] Watch a configurable bookmark folder (e.g., `Shared`) via `browser.bookmarks.onCreated` and `onMoved`.
* [ ] One-click toolbar button (`browser.action.onClicked`) to save the active tab.
* [ ] Tiny `options.html` / `options.js` to configure API URL and watched folder name in `browser.storage.local`.
* [ ] Optionally map sub-folders under `Shared/` directly to tags from Phase 2.

---

## Configuration (Environment Variables)

```bash
LISTEN_ADDR=:8080
BASE_URL=https://bookmarks.example.com
DB_PATH=/data/bookmarks.db
MEDIA_DIR=/data/media
SITE_TITLE=Wonky

# Pocket ID (OIDC)
OIDC_ISSUER_URL=https://id.example.com
OIDC_CLIENT_ID=...
OIDC_CLIENT_SECRET=...              # optional: PKCE alone is supported
OIDC_REDIRECT_URL=https://bookmarks.example.com/auth/callback
OIDC_SCOPES=openid,profile,email

# Session cookie signing. An Ed25519 private key, generated out of band and
# held as a secret (a Fly.io secret in deployment). The public half is derived
# from it, so there is nothing else to generate or distribute.
#   openssl genpkey -algorithm ed25519
# Accepts PEM, or base64 of that PEM where newlines are awkward to pass.
SESSION_PRIVATE_KEY=...
SESSION_LIFETIME=12h                # also how long a leaked cookie stays usable
SECURE_COOKIES=                     # defaults from the BASE_URL scheme

# Restrict writes to these immutable OIDC `sub` claims. Empty means any user
# the identity provider lets through may write.
ALLOWED_SUBS=

# Origins allowed to make credentialed requests, for the extension (Phase 4)
CORS_ORIGINS=

# Optional external screenshot API
SCREENSHOT_PROVIDER_URL=
SCREENSHOT_API_KEY=

# Background metadata fetching
ENRICH_TIMEOUT=15s
ENRICH_ALLOW_PRIVATE=false          # block fetches to private/loopback addresses

LOG_LEVEL=info

# ActivityPub. The domain half of the handle comes from BASE_URL, so the actor
# is @${AP_USERNAME}@<host of BASE_URL>. The keypair is generated on first boot
# and kept in the database, so there is no secret to supply here — but it does
# mean the database is the instance's fediverse identity.
AP_USERNAME=bookmarks
```

---

## Deployment

* [x] Multi-stage `Dockerfile`: build Svelte `dist/` with Node, then compile static Go binary (`CGO_ENABLED=0`) into a distroless/scratch image. Final image is `scratch`; the binary carries its own TLS roots.

* [x] Mount persistent volume for `DB_PATH` and `MEDIA_DIR` (or replicate SQLite via Litestream to Backblaze B2). Fly.io volume at `/data`; Litestream not set up.
* [ ] Register `${BASE_URL}/auth/callback` in Pocket ID.
