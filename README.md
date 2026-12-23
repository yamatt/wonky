# Wonky

A self-hosted bookmark sharing service: one static binary holding a Go API, an
embedded Svelte interface and a SQLite database. Bookmarks are public to read
and shared over RSS; writing needs a Pocket ID (OIDC) login.

Phases 1 to 3 of [PLAN.md](PLAN.md) are built: the core service, tagging and
search, and ActivityPub federation. The Firefox extension (Phase 4) is not,
though the auth model and the CORS configuration are laid out to accommodate
it.

## What it does today

- Save a URL from the web interface or the API, and have its title,
  description, author, publication date and article text extracted for you in
  the background.
- Show each site's favicon, downloaded once per host and cached on disk.
- Capture a screenshot of each bookmark with a local, headless Chromium, or
  through an external provider if you'd rather not run a browser at all.
- Browse bookmarks as a card grid; edit the title, notes and tags, or delete.
- Write notes in Markdown, rendered in the card, in the feed and in the posts
  other servers receive.
- Tag bookmarks and filter by tag, from the UI or the API. Add and remove tags
  one at a time on the card itself.
- Search everything, article text included, with the matching words highlighted.
- Publish everything as an RSS feed at `/feed.xml`, and as an ActivityPub
  actor anyone on Mastodon, GoToSocial or the rest of the fediverse can follow.
- Sign in with Pocket ID, with the session kept in an `HttpOnly` cookie that
  the Firefox extension will be able to reuse.

## Contract first

[`openapi.yaml`](openapi.yaml) is the source of truth. The Go server interface
and models in [src/server/internal/api/openapi.gen.go](src/server/internal/api/openapi.gen.go) and
the TypeScript types in [src/ui/src/lib/api/schema.d.ts](src/ui/src/lib/api/schema.d.ts)
are both generated from it:

```sh
go generate ./...                  # Go server interface and models
npm --prefix src/ui run generate   # TypeScript client types
```

CI regenerates and fails if the committed output has drifted, so the spec and
the code cannot disagree. The running binary serves the exact spec it was built
from at `/api/openapi.yaml`.

| Endpoint | | |
| --- | --- | --- |
| `GET /api/bookmarks` | list, newest first, paginated, `?tag=` to filter, `?q=` to search | public |
| `POST /api/bookmarks` | save a URL | session |
| `GET /api/bookmarks/{id}` | one bookmark | public |
| `PATCH /api/bookmarks/{id}` | edit title, description, notes or tags | session |
| `DELETE /api/bookmarks/{id}` | remove it | session |
| `GET /api/tags` | tags in use, with counts | public |
| `GET /api/me` | current session | public |
| `GET /auth/login` | start the OIDC flow | public |
| `GET /auth/callback` | OIDC redirect URI | public |
| `POST /auth/logout` | clear the session cookie | public |
| `GET /feed.xml` | RSS 2.0 feed | public |
| `GET /bookmarks.gmi` | gemtext page, `?tag=` to filter | public |
| `GET /media/{id}.webp` | cached screenshot | public |
| `GET /api/openapi.yaml` | this contract | public |
| `GET /health` | liveness and readiness | public |

Posting a URL twice is not a duplicate: the id is the first 12 hex characters
of `SHA-256(url)`, so the second save merges into the first. On that second
save tags are *added* and a note is overwritten only if one is supplied, so
re-saving a link never discards what was already there. `PATCH` is how you
replace or clear either.

## How a bookmark is stored

```sql
CREATE TABLE bookmarks (
    id         TEXT PRIMARY KEY,           -- first 12 chars of SHA-256(url)
    url        TEXT NOT NULL UNIQUE,
    metadata   TEXT NOT NULL DEFAULT '{}', -- JSON: title, description, author,
                                           -- published, excerpt, screenshot_path,
                                           -- favicon_path, feed_url
    notes      TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL               -- ISO-8601 UTC
);

CREATE TABLE bookmark_tags (
    bookmark_id TEXT NOT NULL REFERENCES bookmarks (id) ON DELETE CASCADE,
    tag         TEXT NOT NULL,
    PRIMARY KEY (bookmark_id, tag)
);

CREATE TABLE bookmark_content (
    bookmark_id TEXT PRIMARY KEY REFERENCES bookmarks (id) ON DELETE CASCADE,
    text        TEXT NOT NULL,              -- Extracted article body, plain text
    fetched_at  TEXT NOT NULL               -- ISO-8601 UTC
);

CREATE VIRTUAL TABLE bookmark_search USING fts5 (   -- the full-text index
    bookmark_id UNINDEXED, url, title, description,
    author, notes, tags, content,
    tokenize = 'unicode61 remove_diacritics 2'
);
```

The split is deliberate: **what a person types is a column, what was fetched on
their behalf is JSON.** Notes and tags get queried, counted and (in time)
indexed for search, so they are stored properly. Title, description, author,
publication date, excerpt, feed address and the screenshot and favicon paths
are only ever read back out whole, so they live in `metadata` and new ones need
no migration — `excerpt`, `favicon_path` and `feed_url` were all added without
one.

Article text is the exception that earns its own table. It is fetched rather
than typed, so by that rule it belongs in `metadata` — but the metadata
document is read back on every row of every listing, and an article body is two
orders of magnitude larger than the fields beside it. Kept in
`bookmark_content`, a listing never pays for it, and Phase 2 can build an FTS5
index over it without moving anything. It is not exposed through the API: the
only thing that reads it is search, which runs server-side, so article bodies
never cross the wire.

Tags are normalized on the way in — lower-cased, trimmed, spaces turned into
hyphens — so `Read Later`, `read later` and `read-later` are one tag. The same
normalization is applied to `?tag=`, so the filter matches whatever you type.

Schema changes run as numbered migrations tracked by SQLite's `user_version`,
applied on startup. Upgrading an existing instance is just a deploy.

## Reading a page

Enrichment parses the fetched document with
[`go-trafilatura`](https://github.com/markusmobius/go-trafilatura), a port of
the Python [trafilatura](https://github.com/adbar/trafilatura) library, which
reads `<meta>` tags, OpenGraph and JSON-LD together and extracts the article
body with the boilerplate removed.

It was chosen over a Readability port for two of the four fields. Across a
sample of real pages, Readability found a publication date on three of eight
where one existed against trafilatura's six, and returned bylines as the raw
text of the byline element — `Written by Michael Larabel in Linux Kernel on 9
Ma…` where trafilatura returns `Michael Larabel`. Readability's job is to
render a reader view, not to fill in a metadata record.

The cost is size: it adds about 19 MB to the binary, most of it one embedded
language-identification model, taking it from roughly 20 MB to 40 MB. There is
no build tag to shed it. That is bandwidth on deploy rather
than memory at runtime, and the image is still a single static binary on
`scratch`.

Parsing goes through `golang.org/x/net/html`, which implements the WHATWG tree
construction algorithm — the same error recovery a browser performs. Unclosed
tags, misnested elements, `<p>` inside a `<table>` and documents truncated
mid-attribute are repaired rather than rejected, so malformed input yields a
partial answer instead of an error. Extraction returning nothing is not treated
as a failed fetch: thin pages and error pages fall below its minimum content
length while still having a perfectly good title, and a bookmark to one of
those keeps it.

Submitted metadata still wins. A title sent by the extension or the add form is
never replaced by an extracted one; extraction only fills what is missing.

### When a page describes itself, and when it does not

Plenty of sites publish no description at all — `krebsonsecurity.com` serves
neither `og:description` nor `meta name="description"` — which used to leave a
card with nothing under its title. Where extraction found an article but the
page offered no description, the first 1000 characters of that article are
kept as `metadata.excerpt`, and the interface shows it when there is no
description.

**`excerpt` is a separate field, not a filled-in `description`.** The two are
different claims: one is what the page's author wrote about the page, the other
is simply its opening words. Keeping them apart matters for three reasons.

- Each consumer takes what suits it, and all of them fall back to the excerpt
  when there is no description:

  | | shows | trimmed to |
  | --- | --- | --- |
  | card | description, else excerpt | clamped to three lines |
  | RSS `<description>` | description, else excerpt | not trimmed |
  | gemtext page | description, else excerpt | 300 characters |
  | ActivityPub note | description, else excerpt | 200 characters |

  A note shares a bookmark rather than reproducing the page, and Mastodon's
  default limit is 500 characters, which the title, link, notes and tags also
  draw on — so it cuts at 200, on a word boundary. A feed reader shows long
  descriptions happily, so RSS takes the lot. Had the two been one field, none
  of them could have made that choice.
- Enrichment only fills fields that are empty. Had the excerpt been written
  into `description`, a page that later published a real one could never
  replace it.
- A reader can tell which is which, and the card dims an excerpt accordingly.

Storing a generous amount and letting each consumer trim is the point: 1000
characters is the right size for a database, 200 for a post.

### Bylines that are not names

Bylines are filtered before they are kept. A page that names no author but
links its social profiles — usually with `rel="me"`, which is a legitimate
author signal — otherwise has the *text* of that link read as its byline:
krebsonsecurity.com has no author metadata and a footer reading `<a rel="me"
...>Mastodon</a>`, so every article there came back written by "Mastodon". A
wrong byline is worse than none, so platform names, URLs and the like are
refused and the field is simply left empty. The match is on the whole value, so
a real person called "Ada Mastodon" still comes through.

### Two dates, deliberately

A bookmark carries two unrelated dates, and conflating them loses information:

| | | |
| --- | --- | --- |
| `created_at` | column | when the link was added to Wonky |
| `metadata.published` | JSON | when the linked page says it was published |

They can be years apart, and either may be the one you want. `created_at` is
always present; `published` is absent whenever the page declares no date, which
is common.

The RSS feed's `pubDate` is `created_at`, not `published`. An item in this feed
is "this was bookmarked", so dating a 2019 article to 2019 would file it as old
news in a reader and most likely bury it. The interface shows `created_at` for
the same reason; `published` is stored and served by the API but not yet
displayed.

### Favicons

Each card shows the site's favicon, which is downloaded during enrichment and
cached on disk. The `<head>` scan collects every `<link rel="icon">` and
`rel="apple-touch-icon"`, resolving each against `<base href>` if the page sets
one. The largest declared `sizes` wins, `sizes="any"` beats any fixed size
because it is scalable, and an apple-touch icon is taken only when nothing else
is on offer — it is a rounded launcher image, not a favicon. A page that
declares nothing falls back to `/favicon.ico` at the origin, which a great many
sites serve without mentioning.

**Icons are keyed by host, not by bookmark.** Fifty articles from one site
share one file and one download:

```
MEDIA_DIR/icons/{sha256(host)[:12]}.icon
```

The extension on disk is deliberately inert. What comes back may be an ICO, a
PNG or an SVG, and the response is checked to be an image before it is kept —
a site answering `/favicon.ico` with its HTML 404 page and a 200 status is
common enough to be worth refusing. The content type is sniffed again when
serving.

The served path is `/media/icons/{key}.png` regardless of the real format, and
is recorded as `metadata.favicon_path`. The name in that URL is joined to a
directory on disk, so it must match exactly what this service generates —
twelve lowercase hex characters and nothing else — or it is a 404.

Favicons and screenshots are served with their own
`Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline';
sandbox`, which overrides the page policy for those responses. This matters for
SVG: an SVG is a document that can carry script, and it is served from this
service's own origin, where the page policy's `script-src 'self'` would permit
it to run. The per-response policy takes that permission away. The fetch itself
goes through the same guarded client as the page, so an icon URL cannot be used
to reach a private address.

### Feeds

A page that declares an RSS or Atom feed, with `<link rel="alternate">` and the
matching `type`, gets an RSS link on its card. The address is kept as
`metadata.feed_url`. Where a page declares several, the first is used, which is
the main feed rather than, say, a comments one. Only what a page declares is
used: nothing is guessed, and the feed itself is not fetched.

A bookmark saved before this existed picks its feed up when its URL is saved
again.

## Running it

### Locally

```sh
npm --prefix src/ui ci           # install the interface's dependencies
npm --prefix src/ui run build    # build it into src/server/internal/web/dist
CGO_ENABLED=0 go build -o wonky ./src/server
./wonky
```

With no OIDC configured the instance starts read-only, which is enough to look
around. To add bookmarks, point it at Pocket ID:

```sh
cp .env.example .env     # then fill in OIDC_ISSUER_URL and OIDC_CLIENT_ID
set -a && source .env && set +a
./wonky
```

### Developing the interface

Run the Go server and Vite side by side. Vite proxies `/api`, `/auth`,
`/media`, `/feed.xml`, `/bookmarks.gmi` and `/health` to port 8080, so cookies stay same-origin
exactly as they do in production:

```sh
go run ./src/server              # terminal one
npm --prefix src/ui run dev      # terminal two, then open http://localhost:5173
```

To sign in while developing this way, set `BASE_URL=http://localhost:5173` for
the Go server and register that origin's `/auth/callback` in Pocket ID. The
redirect URI Wonky sends is derived from `BASE_URL`, so without this you are
returned to port 8080 after login instead of to Vite.

### With Docker

```sh
docker build -t wonky .
docker run -p 8080:8080 -v wonky-data:/data \
  -e BASE_URL=http://localhost:8080 wonky
```

The release image is Alpine holding one statically linked binary, a headless
Chromium for screenshot capture, and the small set of packages that need:
CA certificates (for the Go binary's own outbound HTTPS, OIDC discovery
included, and for Chromium's own TLS validation), `tini` as PID 1 to reap
Chromium's helper processes, and a basic font set so captured pages are not
full of missing-glyph boxes. Set `DISABLE_SCREENSHOTS=true` if you would
rather not carry Chromium at all and don't want an external provider either
— the image is still the same, just unused.

## Setting up Pocket ID

Wonky needs one OIDC client. Create it in Pocket ID with:

- **Callback URL** — `${BASE_URL}/auth/callback`, matching exactly, scheme and
  port included. Add one entry per origin you sign in from:
  `https://bookmarks.example.com/auth/callback` for the deployed instance, and
  `http://localhost:5173/auth/callback` if you develop against Vite.
- **Client type** — either works. Wonky always uses PKCE, so a public client
  with no secret is fine; set `OIDC_CLIENT_SECRET` only if you make it
  confidential.
- **Scopes** — `openid profile email`. `profile` is what supplies the display
  name in the header; drop it and the interface just says "Signed in".

Pocket ID decides who can reach the client at all, through its own users and
groups. `ALLOWED_SUBS` is a second, narrower gate inside Wonky, and you only
need it if the client is reachable by more people than should be able to write.

To find the value for it, sign in and then open `/api/me` **in the same
browser** — it reports the session from your cookie, so a bare `curl` would
only ever say `{"authenticated":false}`:

```json
{ "authenticated": true, "sub": "a1b2c3d4-...", "name": "Ada" }
```

That `sub` is the immutable subject claim, and the only thing Wonky keys
identity on. Set `ALLOWED_SUBS` to it (comma-separated for several people).

### What to give Wonky, and how

Three values are sensitive and belong in `fly secrets` — never in `fly.toml`,
which is committed:

| Secret | Needed | Where it comes from |
| --- | --- | --- |
| `SESSION_PRIVATE_KEY` | always, in production | `openssl genpkey -algorithm ed25519` |
| `OIDC_CLIENT_SECRET` | only for a confidential client | Pocket ID, when you create the client |
| `SCREENSHOT_API_KEY` | only if you use a paid provider | your screenshot provider |

```sh
# Generate the key to a file, keep a copy somewhere safe, then hand it to Fly.
openssl genpkey -algorithm ed25519 -out session.key
fly secrets set SESSION_PRIVATE_KEY="$(cat session.key)"

fly secrets set OIDC_CLIENT_SECRET="..."
```

Pass the **whole** PEM document, `-----BEGIN PRIVATE KEY-----` and
`-----END PRIVATE KEY-----` included. If your shell or CI mangles the newlines,
either of these is accepted and resolves to the same key:

```sh
fly secrets set SESSION_PRIVATE_KEY="$(base64 -w0 session.key)"   # base64 of the PEM
fly secrets set SESSION_PRIVATE_KEY="$(grep -v -- ----- session.key | tr -d '\n')"
```

`fly secrets set` restarts the machine, so the new key takes effect at once —
and signs out anyone holding a session from the old one. Keep the file out of
the repository (`*.pem`, `*.key` and `*.crt` are gitignored) and a copy of it
somewhere durable: lose it and you cannot reissue the same sessions; leak it
and anyone can mint one.

Everything else is ordinary configuration and lives in `fly.toml` under `[env]`
— `BASE_URL`, `OIDC_ISSUER_URL`, `OIDC_CLIENT_ID`, `ALLOWED_SUBS` and the rest.
A client id is not a credential; it is in every authorization request the
browser makes. Put it in `fly secrets` anyway if you would rather not have it
in the repository, as both arrive as environment variables.

`FLY_API_TOKEN` is not a Wonky variable at all: it is a GitHub Actions secret
used by the deploy workflow.

## Deploying to Fly.io

[`fly.toml`](fly.toml) describes a single machine with one volume for the
database and the screenshot cache. SQLite lives on that volume, so the app must
not scale past one machine; `max_machines_running` enforces it.

Its `[[vm]]` memory (512 MB) is tight once headless Chromium actually
launches — measured at roughly 350 MB on its own for a single ordinary page
— and a heavier page could push the whole machine past it, which Fly deals
with by restarting it rather than gracefully failing just the capture. Raise
it (1024 MB has comfortable headroom) if that turns out to happen in
practice; set `DISABLE_SCREENSHOTS=true` or `SCREENSHOT_PROVIDER_URL` instead
if you'd rather not run Chromium at all.

```sh
fly launch --no-deploy --copy-config --name my-bookmarks
fly volumes create wonky_data --size 1 --region lhr

# See "Setting up Pocket ID" above for where these come from. Keep a copy of
# the signing key: replacing it signs everyone out.
fly secrets set SESSION_PRIVATE_KEY="$(openssl genpkey -algorithm ed25519)"

# BASE_URL, OIDC_ISSUER_URL and OIDC_CLIENT_ID go in fly.toml under [env], and
# BASE_URL must match the app's public URL.
fly deploy
```

The deployed URL has to be registered as a callback URL in Pocket ID before
anyone can sign in.

Pushes to `main` deploy automatically through
[.github/workflows/deploy.yml](.github/workflows/deploy.yml), which needs two
secrets on the `production` environment:

| GitHub secret | |
| --- | --- |
| `FLY_API_TOKEN` | `fly tokens create deploy -x 8760h` |
| `FLY_APP_NAME` | your app's name, passed to `flyctl deploy --app` |

### Keeping the app's identity out of the repository

`fly.toml` names no app and sets no `BASE_URL`, so nothing committed here says
where the instance lives. That costs you two small things:

- **flyctl needs the app name passed in.** Locally, `fly deploy -a <app>`; in
  CI, the `FLY_APP_NAME` secret above.
- **`BASE_URL` has to come from somewhere.** On Fly it does not: the machine is
  given `FLY_APP_NAME`, so the base URL defaults to `https://<app>.fly.dev`. On
  a custom domain, set it as a secret rather than in `fly.toml`:

  ```sh
  fly secrets set BASE_URL="https://bookmarks.example.com"
  ```

Get `BASE_URL` wrong and sign-in breaks first: it is where the OIDC redirect
URI comes from, and Pocket ID rejects any redirect it has not been told about.

The machine suspends when idle and wakes on the first request, so an instance
nobody is reading costs almost nothing.

## Configuration

| Variable | Default | |
| --- | --- | --- |
| `LISTEN_ADDR` | `:8080` | address to bind |
| `BASE_URL` | `https://$FLY_APP_NAME.fly.dev`, else `http://localhost:8080` | the instance's public URL; see below |
| `DB_PATH` | `wonky.db` | SQLite file |
| `MEDIA_DIR` | `media` | screenshot cache |
| `SITE_TITLE` | `Wonky` | shown in the interface and the feed |
| `SITE_DESCRIPTION` | — | shown near the top of the page, for whatever you want to say this instance is for |
| `OIDC_ISSUER_URL` | — | Pocket ID issuer; unset means read-only |
| `OIDC_CLIENT_ID` | — | Pocket ID client |
| `OIDC_CLIENT_SECRET` | — | optional: PKCE alone is supported |
| `OIDC_REDIRECT_URL` | `${BASE_URL}/auth/callback` | override if you front the app differently |
| `OIDC_SCOPES` | `openid,profile,email` | requested scopes |
| `SESSION_PRIVATE_KEY` | generated | PEM Ed25519 key signing the session cookie; unset means everyone is signed out on restart |
| `SESSION_LIFETIME` | `12h` | how long a session lasts, and how long a leaked cookie stays usable |
| `SECURE_COOKIES` | from `BASE_URL` | force the `Secure` flag on or off |
| `ALLOWED_SUBS` | — | restrict writes to these OIDC subject claims |
| `CORS_ORIGINS` | — | extra origins allowed credentialed requests, for the extension |
| `SCREENSHOT_PROVIDER_URL` | — | provider template; see below |
| `SCREENSHOT_API_KEY` | — | sent as `{key}` or as a bearer token |
| `DISABLE_SCREENSHOTS` | `false` | turn screenshot capture off entirely, provider and Chromium alike |
| `CHROMIUM_PATH` | — | override where the headless browser binary is found; unset searches the usual names on `PATH` |
| `ENRICH_TIMEOUT` | `15s` | per-fetch timeout for background metadata |
| `ENRICH_ALLOW_PRIVATE` | `false` | allow outbound fetches — enrichment and federation alike — to private addresses |
| `AP_USERNAME` | `bookmarks` | local part of the fediverse handle; the domain comes from `BASE_URL` |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |

### Screenshots

By default, every bookmark is rendered in a real, headless Chromium and a
screenshot of its viewport is saved — the same browser engine a person would
actually see the page in, no third-party account or API key required. This is
why the container image ships Chromium rather than being a bare `scratch`
binary, and why the Fly machine in `fly.toml` asks for more memory than the
Go binary alone would need.

The browser never fetches a bookmark's URL directly: it is pointed at a small
local proxy (`src/server/internal/safehttp/proxy.go`) that enforces the same
no-private-addresses guard as every other outbound fetch Wonky makes, since a
full browser does its own networking and cannot simply be handed a Go
`DialContext`. `ENRICH_ALLOW_PRIVATE` governs this the same way it governs
enrichment's ordinary fetches.

Set `SCREENSHOT_PROVIDER_URL` to use an external provider instead — useful if
you would rather not run a browser at all, for example on a very small
machine. It is a template: `{url}` is replaced with the percent-encoded
bookmark URL, `{url_raw}` with the URL as it is, and `{key}` with
`SCREENSHOT_API_KEY`. A template with no placeholder has the bookmark URL
appended as a trailing path segment, which is the shape thum.io and similar
services use:

```sh
SCREENSHOT_PROVIDER_URL=https://image.thum.io/get/width/1200
SCREENSHOT_PROVIDER_URL='https://api.screenshotone.com/take?access_key={key}&url={url}'
```

Set `DISABLE_SCREENSHOTS=true` to turn capture off altogether, Chromium and
any provider alike — bookmarks save and federate normally, just without a
thumbnail.

Today every bookmark is captured the same way, whatever it links to. The
capturer is chosen by the bookmark's URL (`selectCapturer` in
`src/server/internal/enrich/enrich.go`), which is deliberately where a future
per-site strategy would hang — embedding a YouTube player instead of
screenshotting it, reading a Mastodon post through its own API, and so on —
without touching anything that calls it.

Images are cached under `MEDIA_DIR` and served at `/media/{id}.webp`. The path
is fixed by the contract; the response carries whatever content type the
capture actually produced (`image/png` for Chromium's own captures, whatever
an external provider returned for those).

## Notes are Markdown

A note is the one piece of a bookmark you write yourself, so it is the one
piece worth formatting: a list of what the page covers, a link to the related
thing, a quote worth keeping. Notes are CommonMark with the GitHub extensions
— tables, task lists, strikethrough, bare URLs becoming links — and a single
newline is a line break, because a note is typed into a textarea where return
means a new line.

**The API carries the source, never the HTML.** `notes` is what was typed, so
an editor round-trips it unchanged, and nothing has to guess whether a string
field is markup. Rendering happens at the edges instead, and there are two of
them:

| Where | What renders it |
| --- | --- |
| The card in the interface | [src/ui/src/lib/markdown.ts](src/ui/src/lib/markdown.ts), marked and DOMPurify |
| `/feed.xml` and ActivityPub `content` | [src/server/internal/markdown](src/server/internal/markdown/markdown.go), goldmark |

A feed reader and a Mastodon timeline have no client to render for them, so
the server has to; the interface is already holding the source, and rendering
it in the browser keeps a round-trip out of an edit. The cost is a renderer in
each language, and **two renderers must be made to agree** — they are
configured deliberately alike, each commented pointing at the other, and the
rules they share are these:

- Raw HTML in the source is escaped and shown as text, neither rendered nor
  dropped: somebody writing about `<details>` should see the word, not a gap.
- Images render as links. The Content-Security-Policy below allows images from
  this origin only — the same reason favicons are cached here rather than
  hotlinked — so a remote `<img>` in a note would be a broken picture that
  told its host who was reading.
- A link may point at `http`, `https`, `mailto` or somewhere on this instance.
  Anything else keeps its text and loses its link.

That last rule has a trap in it worth writing down. Markdown resolves HTML
entity references in a link destination, so `[x](java&#115;cript:alert(1))`
only *becomes* `javascript:` on the way out of the renderer. A scheme check
made before that resolution sees a scheme-less relative URL, waves it through,
and hands the browser a script. Both renderers escape first and inspect the
result, and both have a test for that exact string.

Notes are written by whoever can log in, which is not a reason to trust them:
they are read by everyone else, here and in timelines on servers that are not
ours.

## Gemtext

`/bookmarks.gmi` is the most recent bookmarks, as many as the RSS feed carries,
written in [gemtext](https://geminiprotocol.net/docs/gemtext-specification.gmi),
the page format of the Gemini protocol. `?tag=` narrows it.

It is served over HTTP only. **Wonky does not speak Gemini**: that needs a port
of its own, and on Fly.io a dedicated IPv4 address that costs the same whether
anyone visits or not. The page is there to be copied to a Gemini server, or read
with a client that understands the format; a web browser will show it as plain
text or download it.

Each bookmark's link line begins with the date it was saved, so a Gemini client
can [subscribe](https://geminiprotocol.net/docs/companion/subscription.gmi) to
the page. A note appears as a quote with its Markdown reduced to plain text, and
any links in it listed below, since gemtext has no links inside a sentence.

Gemtext is read line by line and has no way to escape anything, so text taken
from a page is always kept to a single line. A page's description cannot add a
link or a heading of its own.

## Search

`GET /api/bookmarks?q=` searches the URL, title, description, author, notes,
tags and the extracted article text, through an FTS5 index. `?q=` and `?tag=`
combine. Results come back in relevance order rather than by date, and each
carries a `snippet` showing where the match was found — searching article
bodies is hard to trust without being shown what matched.

**Anything may be typed in the box.** FTS5 has its own expression syntax, in
which a stray quote, colon, asterisk, parenthesis or the words `AND`, `OR` and
`NOT` are operators, so `C++ (or rust)` is a syntax error rather than a search.
Every word is therefore wrapped as a quoted phrase, where FTS5 treats it as
literal text. Words are required together and the last is prefix-matched, so
results narrow as you type. A query with no letters or digits in it is ignored
and you get the ordinary listing back.

Ranking is bm25, weighted by field: a title counts for ten, notes for six, tags
five, description four, author three, the URL two, and article text one. Article
text is weighted lowest because there is so much of it that an incidental
mention would otherwise outrank a page actually about the subject. Notes are
weighted high because they are the one field you wrote yourself.

A note is indexed as the text it renders to, not as its Markdown source. The
source would put `**` in the index, where a stray asterisk could count as a
word, would file a bookmark under the hostname of every link in its note, and
would have `snippet()` quote the markup back at you. The reindex that runs
inside every write transaction renders the note down to its words first.

### The snippet carries no markup

`snippet` is a list of plain-text runs, each flagged as part of the match or
not. Concatenating them gives the excerpt; the client decides how to show the
matching ones. The interface wraps them in `<mark>`.

It would have been easier to return `…<mark>write-ahead</mark> logging…` as a
string, and that is what this did at first. It was the wrong call. The excerpt
is built from the text of whatever page was bookmarked, so returning markup
puts an escaping obligation on every consumer, and any consumer that forgets
has an injection bug. Worse, the obligation is invisible: a string field gives
no hint that it must be treated differently from `title` or `notes`.

Runs of plain text have no such obligation. There is nothing to sanitize,
because nothing is ever markup:

```json
"snippet": [
  { "text": "…the classic reader-writer contention problem, which " },
  { "text": "write-ahead", "match": true },
  { "text": " " },
  { "text": "logging", "match": true },
  { "text": " turns into…" }
]
```

A page containing `<script>` comes back with those characters in `text`, where
they are data like any other. The interface renders every run with ordinary
templating, which escapes as a matter of course — there is no `{@html}`
anywhere in the codebase.

**This is why no sanitizer is needed.** A sanitizer — Python's `bleach`, or
`bluemonday` in Go — takes untrusted HTML and filters it to a safe subset. That
is a hard problem: it must parse hostile markup and decide what is safe, which
is why mutation-XSS payloads using SVG and MathML namespace confusion keep
defeating sanitizers, and part of why `bleach` was deprecated in 2023. The
right move is not to do it better but to never be in that position, which is
what passing plain text achieves. `search_test.go` runs the classic sanitizer
bypasses through this path and asserts that none of them can influence a run —
not because they are recognised, but because nothing is ever parsed as HTML.

A sanitizer would only become the right tool if article *HTML* were kept and
rendered — a reader view, say, where paragraphs and links matter. Trafilatura
can emit that as well as plain text. If that is ever built, `bluemonday` is the
Go equivalent to reach for, applied to that HTML alone.

The Content-Security-Policy described under [Security
headers](#security-headers) is a further backstop, not the guarantee.

### Keeping the index honest

The index is a standalone FTS5 table rather than an external-content one. It
draws text from three tables and `content=` can only name one, so the
external-content form would need a view to point at. That works — a view over
the three tables, with the index rebuilt from it — and is several times
smaller, because a standalone table keeps its own copy of every article body in
its `_content` shadow table. The copy is the trade accepted here: the index
never depends on a view staying in step with it, and the disk it sits on grows
on demand. It is kept in step from Go rather than by trigger — one `reindex` call
inside the transaction of every write path, so the index commits or rolls back
with the data it describes. Deleting a bookmark removes its row explicitly,
since an FTS5 table takes no foreign key and would otherwise keep serving a
bookmark that no longer exists.

Migration 4 backfills every existing bookmark, so an instance upgrades into a
populated index rather than one that only knows about things saved afterwards.

## Federation

The instance is a fediverse account. Someone on Mastodon, GoToSocial or
anything else that speaks ActivityPub searches for
`@bookmarks@your-domain`, follows it, and every bookmark you save afterwards
arrives in their timeline with its title, description, your notes and your tags
as hashtags.

There is nothing to switch on. An instance always publishes an actor; it just
has no followers until somebody follows it.

| Endpoint | |
| --- | --- |
| `/.well-known/webfinger` | turns the handle into an actor URL — the first lookup a remote server does |
| `/ap/actor` | the `Service` document, with the public key signatures are checked against |
| `/ap/inbox` | `POST` only: `Follow`, `Undo` of a follow, and a departing server's `Delete` |
| `/ap/outbox` | an `OrderedCollection` of recent bookmarks, as `Create` → `Note` |
| `/ap/followers` | the count; see below |
| `/ap/following` | always empty; this instance follows nobody |
| `/ap/bookmarks/{id}` | one bookmark as a `Note`, at the id its activities name |

These are not in `openapi.yaml`. The contract describes the REST API the
interface and the extension speak; ActivityPub is specified by the W3C, and
restating it in a second document would only invite the two to disagree. What
the interface needs — the handle and the follower count — is exposed through
`GET /api/federation`, which is in the contract.

### The actor is a `Service`, not a `Person`

A departure from the plan, and a deliberate one: nobody is typing these posts.
Mastodon renders a `Service` with a "bot" badge, which is the right thing to
tell a reader about an automated bookmark stream, and every implementation
allows following one.

### The keypair is the instance's identity

RSA-2048, generated on first boot and kept in `ap_keys`. Unlike the session
key it is not an environment variable, because it is *published*: every server
that has followed this one has cached it. Rotating it by changing a
configuration value would silently break every signature until each of those
caches expired, so it lives in the database beside the followers it
authenticates to, and is never regenerated once written.

Two consequences worth knowing. Restoring an old database backup over a live
one restores an old key, and signatures will fail until remote servers refetch
the actor. And if two processes ever boot against one fresh database, whichever
writes its key first wins — the other adopts it rather than overwriting, so the
instance can only ever have one identity.

### What the inbox trusts

The inbox is the one endpoint that acts on an unauthenticated request, so the
order of its checks is the security model:

1. Read a bounded body.
2. Find out which key the signature claims, and fetch that actor document.
3. Check that the document was found where it says it lives, and that the key
   belongs to the actor publishing it — otherwise a hostile server could hand
   back a document claiming to be somebody else's account, and its key would
   then verify that account's signatures.
4. Check the signature covers `(request-target)`, `host`, `date` and `digest`.
   A signature protects only what it covers; one over the date alone verifies
   perfectly and protects nothing.
5. Check the `Digest` header is the digest of the body that actually arrived.
   Verifying the signature proves the header was not altered, not that it
   describes this body.
6. Check the signer is the actor the activity claims to be from. Without this,
   anyone with a valid key could post an activity in somebody else's name and
   have it accepted because the signature checked out.

Only then is the activity read. Fetching an actor is itself a request to a host
chosen by an unauthenticated stranger, so it goes through the same
private-address guard as enrichment — see `src/server/internal/safehttp`.

Anything the inbox handles answers `202 Accepted`, including the activities it
deliberately ignores. A `Like` arriving at a bookmark feed is received and
dropped; answering `4xx` would only make the far server retry it.

The one exception to all of this is a server deleting itself. Its key is
already gone, so the fetch that would verify the signature fails by design: an
unverifiable `Delete` whose object is the actor sending it removes that
follower, and is logged as having been taken on trust.

### Delivery is fire and forget

One signed `POST` per distinct inbox, in the background, with failures logged
and not retried. Followers on one server share its `sharedInbox`, so a crowd on
one Mastodon instance costs one request rather than a hundred.

A follower whose server was down when a bookmark was saved does not get a
second chance at that activity — `/ap/outbox` and `/feed.xml` are the catch-up
path. That is the bargain "lightweight federation" makes, and it is why there
is no delivery queue table.

A broadcast waits for enrichment rather than going out when the bookmark is
saved. A bookmark is saved and returned before anything is known about it but
its URL, so an activity sent at that moment would carry a bare link with no
title, no description and no screenshot. Editing a bookmark sends an `Update`,
and deleting one sends a `Delete` — retracting matters more than announcing,
since a bookmark removed here should not go on being shown by every server that
received it.

### Followers are counted, not named

`/ap/followers` reports its real total and serves empty pages. A follower's
identity is theirs rather than this instance's to publish, and nothing in the
protocol needs it. Mastodon does the same for a hidden follower list, so remote
servers already handle it.

## Security headers

Every response carries `X-Content-Type-Options: nosniff`, `X-Frame-Options:
DENY`, `Referrer-Policy: strict-origin-when-cross-origin` and a
Content-Security-Policy:

```
default-src 'none'; script-src 'self'; style-src 'self';
img-src 'self' data:; font-src 'self'; connect-src 'self';
form-action 'self'; base-uri 'none'; frame-ancestors 'none'
```

The interface is one embedded bundle that loads nothing from anywhere else, so
everything is denied by default and allowed back a directive at a time. No
`unsafe-inline`, no `unsafe-eval`, no wildcards — the build emits no inline
script and no `style=` attributes, so none are needed. The one `data:` is the
favicon in `index.html`, which is an inline SVG.

Nothing in the interface renders untrusted markup — search snippets arrive as
plain text runs, and every template escapes — so the policy is defence in
depth rather than the thing standing between a bookmarked page and the DOM. It
is worth having anyway: `script-src 'self'` means that a future mistake which
did put markup in the DOM still could not run an injected `<script>` or an
inline `onerror=` handler.

Cached images under `/media/` get a stricter policy of their own, which
replaces the one above for those responses:

```
default-src 'none'; style-src 'unsafe-inline'; sandbox
```

Those files were downloaded from other people's sites and are served from this
origin, so the page policy's `script-src 'self'` would apply to them. That is
fine for a PNG and not fine for an SVG, which is a document format that can
carry script: navigating straight to one would be enough. `sandbox` puts the
response in a unique opaque origin with scripting switched off, which costs an
image nothing and removes the question of which SVGs are safe — the sanitizing
trap again, in a different shape.

## Identity and permissions

Ownership is keyed on the OIDC `sub` claim and nothing else — never an email
address or a username, both of which can be reassigned.

A session is a stateless cookie signed with an Ed25519 key, which is what keeps
Phase 1 to a single database table. The key is generated out of band and held
as a secret:

```sh
openssl genpkey -algorithm ed25519     # -> SESSION_PRIVATE_KEY
```

Signing with a key rather than a shared secret means the verifying half can be
published — useful if a proxy or a later phase ever needs to check a session
without being able to mint one — and the cookie names the key that signed it,
so a cookie from a replaced key is rejected as unknown rather than as corrupt.

The trade-off to understand: **there is no server-side revocation.** Nothing is
stored about a session, so `POST /auth/logout` clears the browser's cookie but
cannot invalidate a copy of it. A leaked cookie stays usable until it expires,
which is why `SESSION_LIFETIME` defaults to 12 hours — that window is the blast
radius. Replacing `SESSION_PRIVATE_KEY` invalidates every session at once and
is the only immediate lever. If per-session revocation matters to you later, a
`sessions` table is the way to get it.

Reads are public by design: bookmarks are meant to be shared, and Phase 3's
federation endpoints will be public too. Writes need a session, and
`ALLOWED_SUBS` narrows that to named users.

Background metadata fetches refuse to connect to private, loopback and
link-local addresses, so saving `http://169.254.169.254/` cannot be used to
probe the network the instance runs on. Set `ENRICH_ALLOW_PRIVATE=true` if you
are deliberately bookmarking things on your own LAN.

## Layout

```
openapi.yaml                   the contract everything else is generated from
spec.go                        embeds it, so the binary serves what it implements
src/server/main.go             entry point
src/server/internal/activitypub/ actor, inbox, outbox, HTTP signatures, delivery
src/server/internal/api/       handlers, routing, generated server interface
src/server/internal/auth/      Pocket ID OIDC flow, session cookie, requireAuth
src/server/internal/config/    environment configuration
src/server/internal/enrich/    background metadata, article text and screenshot fetching
src/server/internal/feed/      RSS and gemtext rendering
src/server/internal/markdown/  note Markdown, rendered for the feed and the fediverse
src/server/internal/safehttp/  the outbound-request guard both of those share
src/server/internal/store/     SQLite schema and queries
src/server/internal/textutil/  text trimming shared by the published formats
src/server/internal/web/       //go:embed of the built interface
src/ui/                        Svelte 5 + Vite interface
src/extension/                 Firefox WebExtension (Phase 4, not built yet)
```

## Tests

```sh
go test -race ./...              # Go tests
npm --prefix src/ui run check    # type-check the interface
go vet ./... && gofmt -l .       # lint
```

[.github/workflows/test.yml](.github/workflows/test.yml) runs all of this on
every pull request, along with a container build and a smoke test against the
running image.

## Licence

MIT. See [LICENSE](LICENSE).
