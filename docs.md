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

The split is deliberate: **what a person types is a column, what was fetched on their behalf is JSON.** Notes and tags get queried, counted and (in time) indexed for search, so they are stored properly. Title, description, author, publication date, excerpt, feed address and the screenshot and favicon paths are only ever read back out whole, so they live in `metadata` and new ones need no migration — `excerpt`, `favicon_path` and `feed_url` were all added without one.

Article text is the exception that earns its own table. It is fetched rather than typed, so by that rule it belongs in `metadata` — but the metadata document is read back on every row of every listing, and an article body is two orders of magnitude larger than the fields beside it. Kept in `bookmark_content`, a listing never pays for it, and Phase 2 can build an FTS5 index over it without moving anything. It is not exposed through the API: the only thing that reads it is search, which runs server-side, so article bodies never cross the wire.

Tags are normalized on the way in — lower-cased, trimmed, spaces turned into hyphens — so `Read Later`, `read later` and `read-later` are one tag. The same normalization is applied to `?tag=`, so the filter matches whatever you type.

Schema changes run as numbered migrations tracked by SQLite's `user_version`, applied on startup. Upgrading an existing instance is just a deploy.

## Reading a page

Enrichment parses the fetched document with [`go-trafilatura`](https://github.com/markusmobius/go-trafilatura), a port of the Python [trafilatura](https://github.com/adbar/trafilatura) library, which reads `<meta>` tags, OpenGraph and JSON-LD together and extracts the article body with the boilerplate removed.

It was chosen over a Readability port for two of the four fields. Across a sample of real pages, Readability found a publication date on three of eight where one existed against trafilatura's six, and returned bylines as the raw text of the byline element — `Written by Michael Larabel in Linux Kernel on 9 Ma…` where trafilatura returns `Michael Larabel`. Readability's job is to render a reader view, not to fill in a metadata record.

The cost is size: it adds about 19 MB to the binary, most of it one embedded language-identification model, taking it from roughly 20 MB to 40 MB. There is no build tag to shed it. That is bandwidth on deploy rather than memory at runtime, and the image is still a single static binary on `scratch`.

Parsing goes through `golang.org/x/net/html`, which implements the WHATWG tree construction algorithm — the same error recovery a browser performs. Unclosed tags, misnested elements, `<p>` inside a `<table>` and documents truncated mid-attribute are repaired rather than rejected, so malformed input yields a partial answer instead of an error. Extraction returning nothing is not treated as a failed fetch: thin pages and error pages fall below its minimum content length while still having a perfectly good title, and a bookmark to one of those keeps it.

Submitted metadata still wins. A title sent by the extension or the add form is never replaced by an extracted one; extraction only fills what is missing.

### When a page describes itself, and when it does not

Plenty of sites publish no description at all — `krebsonsecurity.com` serves neither `og:description` nor `meta name="description"` — which used to leave a card with nothing under its title. Where extraction found an article but the page offered no description, the first 1000 characters of that article are kept as `metadata.excerpt`, and the interface shows it when there is no description.

**`excerpt` is a separate field, not a filled-in `description`.** The two are different claims: one is what the page's author wrote about the page, the other is simply its opening words. Keeping them apart matters for three reasons.

- Each consumer takes what suits it, and all of them fall back to the excerpt when there is no description:

  | | shows | trimmed to |
  | --- | --- | --- |
  | card | description, else excerpt | clamped to three lines |
  | RSS `<description>` | description, else excerpt | not trimmed |
  | gemtext page | description, else excerpt | 300 characters |
  | ActivityPub note | description, else excerpt | 200 characters |

  A note shares a bookmark rather than reproducing the page, and Mastodon's default limit is 500 characters, which the title, link, notes and tags also draw on — so it cuts at 200, on a word boundary. A feed reader shows long descriptions happily, so RSS takes the lot. Had the two been one field, none of them could have made that choice.
- Enrichment only fills fields that are empty. Had the excerpt been written into `description`, a page that later published a real one could never replace it.
- A reader can tell which is which, and the card dims an excerpt accordingly.

Storing a generous amount and letting each consumer trim is the point: 1000 characters is the right size for a database, 200 for a post.

### Bylines that are not names

Bylines are filtered before they are kept. A page that names no author but links its social profiles — usually with `rel="me"`, which is a legitimate author signal — otherwise has the *text* of that link read as its byline: krebsonsecurity.com has no author metadata and a footer reading `<a rel="me" ...>Mastodon</a>`, so every article there came back written by "Mastodon". A wrong byline is worse than none, so platform names, URLs and the like are refused and the field is simply left empty. The match is on the whole value, so a real person called "Ada Mastodon" still comes through.

### Two dates, deliberately

A bookmark carries two unrelated dates, and conflating them loses information:

| | | |
| --- | --- | --- |
| `created_at` | column | when the link was added to Wonky |
| `metadata.published` | JSON | when the linked page says it was published |

They can be years apart, and either may be the one you want. `created_at` is always present; `published` is absent whenever the page declares no date, which is common.

The RSS feed's `pubDate` is `created_at`, not `published`. An item in this feed is "this was bookmarked", so dating a 2019 article to 2019 would file it as old news in a reader and most likely bury it. The interface shows `created_at` for the same reason; `published` is stored and served by the API but not yet displayed.

### Favicons

Each card shows the site's favicon, which is downloaded during enrichment and cached on disk. The `<head>` scan collects every `<link rel="icon">` and `rel="apple-touch-icon"`, resolving each against `<base href>` if the page sets one. The largest declared `sizes` wins, `sizes="any"` beats any fixed size because it is scalable, and an apple-touch icon is taken only when nothing else is on offer — it is a rounded launcher image, not a favicon. A page that declares nothing falls back to `/favicon.ico` at the origin, which a great many sites serve without mentioning.

**Icons are keyed by host, not by bookmark.** Fifty articles from one site share one file and one download:

```
MEDIA_DIR/icons/{sha256(host)[:12]}.icon
```

The extension on disk is deliberately inert. What comes back may be an ICO, a PNG or an SVG, and the response is checked to be an image before it is kept — a site answering `/favicon.ico` with its HTML 404 page and a 200 status is common enough to be worth refusing. The content type is sniffed again when serving.

The served path is `/media/icons/{key}.png` regardless of the real format, and is recorded as `metadata.favicon_path`. The name in that URL is joined to a directory on disk, so it must match exactly what this service generates — twelve lowercase hex characters and nothing else — or it is a 404.

Favicons and screenshots are served with their own `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'; sandbox`, which overrides the page policy for those responses. This matters for SVG: an SVG is a document that can carry script, and it is served from this service's own origin, where the page policy's `script-src 'self'` would permit it to run. The per-response policy takes that permission away. The fetch itself goes through the same guarded client as the page, so an icon URL cannot be used to reach a private address.

### Feeds

A page that declares an RSS or Atom feed, with `<link rel="alternate">` and the matching `type`, gets an RSS link on its card. The address is kept as `metadata.feed_url`. Where a page declares several, the first is used, which is the main feed rather than, say, a comments one. Only what a page declares is used: nothing is guessed, and the feed itself is not fetched.

A bookmark saved before this existed picks its feed up when its URL is saved again.

## Content Sanitisation

A page containing `<script>` comes back with those characters in `text`, where they are data like any other. The interface renders every run with ordinary templating, which escapes as a matter of course — there is no `{@html}` anywhere in the codebase.

**This is why no sanitizer is needed.** A sanitizer — Python's `bleach`, or `bluemonday` in Go — takes untrusted HTML and filters it to a safe subset. That is a hard problem: it must parse hostile markup and decide what is safe, which is why mutation-XSS payloads using SVG and MathML namespace confusion keep defeating sanitizers, and part of why `bleach` was deprecated in 2023. The right move is not to do it better but to never be in that position, which is what passing plain text achieves. `search_test.go` runs the classic sanitizer bypasses through this path and asserts that none of them can influence a run — not because they are recognised, but because nothing is ever parsed as HTML.

A sanitizer would only become the right tool if article *HTML* were kept and rendered — a reader view, say, where paragraphs and links matter. Trafilatura can emit that as well as plain text. If that is ever built, `bluemonday` is the Go equivalent to reach for, applied to that HTML alone.

The Content-Security-Policy described under [Security headers](#security-headers) is a further backstop, not the guarantee.

## Federation

The instance is a fediverse account. Someone on Mastodon, GoToSocial or anything else that speaks ActivityPub searches for `@bookmarks@your-domain`, follows it, and every bookmark you save afterwards arrives in their timeline with its title, description, your notes and your tags as hashtags.

There is nothing to switch on. An instance always publishes an actor; it just has no followers until somebody follows it.

The endpoints are not in `openapi.yaml`. The contract describes the REST API the interface and the extension speak; ActivityPub is specified by the W3C, and restating it in a second document would only invite the two to disagree. What the interface needs — the handle and the follower count — is exposed through `GET /api/federation`, which is in the contract.

### The actor is a `Service`, not a `Person`

A departure from the plan, and a deliberate one: nobody is typing these posts. Mastodon renders a `Service` with a "bot" badge, which is the right thing to tell a reader about an automated bookmark stream, and every implementation allows following one.

### The keypair is the instance's identity

RSA-2048, generated on first boot and kept in `ap_keys`. Unlike the session key it is not an environment variable, because it is *published*: every server that has followed this one has cached it. Rotating it by changing a configuration value would silently break every signature until each of those caches expired, so it lives in the database beside the followers it authenticates to, and is never regenerated once written.

Two consequences worth knowing. Restoring an old database backup over a live one restores an old key, and signatures will fail until remote servers refetch the actor. And if two processes ever boot against one fresh database, whichever writes its key first wins — the other adopts it rather than overwriting, so the instance can only ever have one identity.

### What the inbox trusts

The inbox is the one endpoint that acts on an unauthenticated request, so the order of its checks is the security model:

1. Read a bounded body.
2. Find out which key the signature claims, and fetch that actor document.
3. Check that the document was found where it says it lives, and that the key belongs to the actor publishing it — otherwise a hostile server could hand back a document claiming to be somebody else's account, and its key would then verify that account's signatures.
4. Check the signature covers `(request-target)`, `host`, `date` and `digest`. A signature protects only what it covers; one over the date alone verifies perfectly and protects nothing.
5. Check the `Digest` header is the digest of the body that actually arrived. Verifying the signature proves the header was not altered, not that it describes this body.
6. Check the signer is the actor the activity claims to be from. Without this, anyone with a valid key could post an activity in somebody else's name and have it accepted because the signature checked out.

Only then is the activity read. Fetching an actor is itself a request to a host chosen by an unauthenticated stranger, so it goes through the same private-address guard as enrichment — see `src/server/internal/safehttp`.

Anything the inbox handles answers `202 Accepted`, including the activities it deliberately ignores. A `Like` arriving at a bookmark feed is received and dropped; answering `4xx` would only make the far server retry it.

The one exception to all of this is a server deleting itself. Its key is already gone, so the fetch that would verify the signature fails by design: an unverifiable `Delete` whose object is the actor sending it removes that follower, and is logged as having been taken on trust.

### Delivery is fire and forget

One signed `POST` per distinct inbox, in the background, with failures logged and not retried. Followers on one server share its `sharedInbox`, so a crowd on one Mastodon instance costs one request rather than a hundred.

A follower whose server was down when a bookmark was saved does not get a second chance at that activity — `/ap/outbox` and `/feed.xml` are the catch-up path. That is the bargain "lightweight federation" makes, and it is why there is no delivery queue table.

A broadcast waits for enrichment rather than going out when the bookmark is saved. A bookmark is saved and returned before anything is known about it but its URL, so an activity sent at that moment would carry a bare link with no title, no description and no screenshot. Editing a bookmark sends an `Update`, and deleting one sends a `Delete` — retracting matters more than announcing, since a bookmark removed here should not go on being shown by every server that received it.

### Followers are counted, not named

`/ap/followers` reports its real total and serves empty pages. A follower's identity is theirs rather than this instance's to publish, and nothing in the protocol needs it. Mastodon does the same for a hidden follower list, so remote servers already handle it.

## Security headers

Every response carries `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: strict-origin-when-cross-origin` and a Content-Security-Policy:

```
default-src 'none'; script-src 'self'; style-src 'self';
img-src 'self' data:; font-src 'self'; connect-src 'self';
form-action 'self'; base-uri 'none'; frame-ancestors 'none'
```

The interface is one embedded bundle that loads nothing from anywhere else, so everything is denied by default and allowed back a directive at a time. No `unsafe-inline`, no `unsafe-eval`, no wildcards — the build emits no inline script and no `style=` attributes, so none are needed. The one `data:` is the favicon in `index.html`, which is an inline SVG.

Nothing in the interface renders untrusted markup — search snippets arrive as plain text runs, and every template escapes — so the policy is defence in depth rather than the thing standing between a bookmarked page and the DOM. It is worth having anyway: `script-src 'self'` means that a future mistake which did put markup in the DOM still could not run an injected `<script>` or an inline `onerror=` handler.

Cached images under `/media/` get a stricter policy of their own, which replaces the one above for those responses:

```
default-src 'none'; style-src 'unsafe-inline'; sandbox
```

Those files were downloaded from other people's sites and are served from this origin, so the page policy's `script-src 'self'` would apply to them. That is fine for a PNG and not fine for an SVG, which is a document format that can carry script: navigating straight to one would be enough. `sandbox` puts the response in a unique opaque origin with scripting switched off, which costs an image nothing and removes the question of which SVGs are safe — the sanitizing trap again, in a different shape.

## Identity and permissions

Ownership is keyed on the OIDC `sub` claim and nothing else — never an email address or a username, both of which can be reassigned.

A session is a stateless cookie signed with an Ed25519 key, which is what keeps Phase 1 to a single database table. The key is generated out of band and held as a secret:

```sh
openssl genpkey -algorithm ed25519     # -> SESSION_PRIVATE_KEY
```

Signing with a key rather than a shared secret means the verifying half can be published — useful if a proxy or a later phase ever needs to check a session without being able to mint one — and the cookie names the key that signed it, so a cookie from a replaced key is rejected as unknown rather than as corrupt.

The trade-off to understand: **there is no server-side revocation.** Nothing is stored about a session, so `POST /auth/logout` clears the browser's cookie but cannot invalidate a copy of it. A leaked cookie stays usable until it expires, which is why `SESSION_LIFETIME` defaults to 12 hours — that window is the blast radius. Replacing `SESSION_PRIVATE_KEY` invalidates every session at once and is the only immediate lever. If per-session revocation matters to you later, a `sessions` table is the way to get it.

Reads are public by design: bookmarks are meant to be shared, and Phase 3's federation endpoints will be public too. Writes need a session, and `ALLOWED_SUBS` narrows that to named users.

Background metadata fetches refuse to connect to private, loopback and link-local addresses, so saving `http://169.254.169.254/` cannot be used to probe the network the instance runs on. Set `ENRICH_ALLOW_PRIVATE=true` if you are deliberately bookmarking things on your own LAN.
