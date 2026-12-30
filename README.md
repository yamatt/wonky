# Wonky

Wonky is a self-hosted bookmark sharing service.

It is one static binary holding a Go API, an embedded Svelte interface and a SQLite database.

Bookmarks are public to read and shared over RSS while adding bookmarks need a Pocket ID (OIDC) login.

It is vibe coded, but based on a strict contract with an OpenAPI spec and a PLAN file to keep it in check.

The idea is if you find something interesting on the web, you add it to Wonky. This then publicises it through RSS feeds and ActivityPub (Mastodon).

## What it does today

- Save a URL from the web interface or the API, and have its title, description, author, publication date and article text extracted for you in the background.
- Show each site's favicon, downloaded once per host and cached on disk.
- Capture a screenshot of each bookmark with a local, headless Chromium, or through an external provider if you'd rather not run a browser at all.
- Browse bookmarks as a card grid; edit the title, notes and tags, or delete.
- Write notes in Markdown, rendered in the card, in the feed and in the posts other servers receive.
- Tag bookmarks and filter by tag, from the UI or the API. Add and remove tags one at a time on the card itself.
- Search everything, article text included, with the matching words highlighted.
- Publish everything as an RSS feed at `/feed.xml`, and as an ActivityPub actor anyone on Mastodon, GoToSocial or the rest of the fediverse can follow.
- Sign in with Pocket ID, with the session kept in an `HttpOnly` cookie that the Firefox extension will be able to reuse.

## Contract first

[`openapi.yaml`](openapi.yaml) is the source of truth. The Go server interface and models in [src/server/internal/api/openapi.gen.go](src/server/internal/api/openapi.gen.go) and the TypeScript types in [src/ui/src/lib/api/schema.d.ts](src/ui/src/lib/api/schema.d.ts) are both generated from it:

```sh
go generate ./...                  # Go server interface and models
npm --prefix src/ui run generate   # TypeScript client types
```

CI regenerates and fails if the committed output has drifted, so the spec and the code cannot disagree. The running binary serves the exact spec it was built from at `/api/openapi.yaml`.

## Running it

### Locally

```sh
npm --prefix src/ui ci           # install the interface's dependencies
npm --prefix src/ui run build    # build it into src/server/internal/web/dist
CGO_ENABLED=0 go build -o wonky ./src/server
./wonky
```

With no OIDC configured the instance starts read-only, which is enough to look around. To add bookmarks, point it at Pocket ID:

```sh
cp .env.example .env     # then fill in OIDC_ISSUER_URL and OIDC_CLIENT_ID
set -a && source .env && set +a
./wonky
```

### Developing the interface

Run the Go server and Vite side by side. Vite proxies `/api`, `/auth`, `/media`, `/feed.xml`, `/bookmarks.gmi` and `/health` to port 8080, so cookies stay same-origin exactly as they do in production:

```sh
go run ./src/server              # terminal one
npm --prefix src/ui run dev      # terminal two, then open http://localhost:5173
```

To sign in while developing this way, set `BASE_URL=http://localhost:5173` for the Go server and register that origin's `/auth/callback` in Pocket ID. The redirect URI Wonky sends is derived from `BASE_URL`, so without this you are returned to port 8080 after login instead of to Vite.

### With Docker

```sh
docker build -t wonky .
docker run -p 8080:8080 -v wonky-data:/data \
  -e BASE_URL=http://localhost:8080 wonky
```

The release image is Alpine holding one statically linked binary, a headless Chromium for screenshot capture, and the small set of packages that need: CA certificates (for the Go binary's own outbound HTTPS, OIDC discovery included, and for Chromium's own TLS validation), `tini` as PID 1 to reap Chromium's helper processes, and a basic font set so captured pages are not full of missing-glyph boxes. Set `DISABLE_SCREENSHOTS=true` if you would rather not carry Chromium at all and don't want an external provider either — the image is still the same, just unused.

## Setting up OIDC

Wonky needs one OIDC client. It is tested with Pocket ID.

- **Callback URL** — `${BASE_URL}/auth/callback`, matching exactly, scheme and port included. Add one entry per origin you sign in from: `https://bookmarks.example.com/auth/callback` for the deployed instance, and `http://localhost:5173/auth/callback` if you develop against Vite.
- **Client type** — either works. Wonky always uses PKCE, so a public client with no secret is fine; set `OIDC_CLIENT_SECRET` only if you make it confidential.
- **Scopes** — `openid profile email`. `profile` is what supplies the display name in the header; drop it and the interface just says "Signed in".

Pocket ID decides who can reach the client at all, through its own users and groups. `ALLOWED_SUBS` is a second, narrower gate inside Wonky, and you only need it if the client is reachable by more people than should be able to write.

To find the value for it, sign in and then open `/api/me` **in the same browser** — it reports the session from your cookie, so a bare `curl` would only ever say `{"authenticated":false}`:

```json
{ "authenticated": true, "sub": "a1b2c3d4-...", "name": "Ada" }
```

That `sub` is the immutable subject claim, and the only thing Wonky keys identity on. Set `ALLOWED_SUBS` to it (comma-separated for several people).

### What to give Wonky, and how

Three values are sensitive and belong in `fly secrets` — never in `fly.toml`, which is committed:

| Secret | Needed | Where it comes from |
| --- | --- | --- |
| `SESSION_PRIVATE_KEY` | always, in production | `openssl genpkey -algorithm ed25519` |
| `OIDC_CLIENT_SECRET` | only for a confidential client | Pocket ID, when you create the client |

```sh
# Generate the key to a file, keep a copy somewhere safe, then hand it to Fly.
openssl genpkey -algorithm ed25519 -out session.key
fly secrets set SESSION_PRIVATE_KEY="$(cat session.key)"

fly secrets set OIDC_CLIENT_SECRET="..."
```

Pass the **whole** PEM document, `-----BEGIN PRIVATE KEY-----` and `-----END PRIVATE KEY-----` included. If your shell or CI mangles the newlines, either of these is accepted and resolves to the same key:

```sh
fly secrets set SESSION_PRIVATE_KEY="$(base64 -w0 session.key)"   # base64 of the PEM
fly secrets set SESSION_PRIVATE_KEY="$(grep -v -- ----- session.key | tr -d '\n')"
```

`fly secrets set` restarts the machine, so the new key takes effect at once — and signs out anyone holding a session from the old one. Keep the file out of the repository (`*.pem`, `*.key` and `*.crt` are gitignored) and a copy of it somewhere durable: lose it and you cannot reissue the same sessions; leak it and anyone can mint one.

Everything else is ordinary configuration and lives in `fly.toml` under `[env]` — `BASE_URL`, `OIDC_ISSUER_URL`, `OIDC_CLIENT_ID`, `ALLOWED_SUBS` and the rest. A client id is not a credential; it is in every authorization request the browser makes. Put it in `fly secrets` anyway if you would rather not have it in the repository, as both arrive as environment variables.

`FLY_API_TOKEN` is not a Wonky variable at all: it is a GitHub Actions secret used by the deploy workflow.

## Tests

```sh
go test -race ./...              # Go tests
npm --prefix src/ui run check    # type-check the interface
go vet ./... && gofmt -l .       # lint
```

[.github/workflows/test.yml](.github/workflows/test.yml) runs all of this on every pull request, along with a container build and a smoke test against the running image.

## Deploying to Fly.io

[`fly.toml`](fly.toml) describes a single machine with one volume for the database and the screenshot cache. SQLite lives on that volume, so the app must not scale past one machine; `max_machines_running` enforces it.

Its `[[vm]]` memory (512 MB) is tight once headless Chromium actually launches — measured at roughly 350 MB on its own for a single ordinary page — and a heavier page could push the whole machine past it, which Fly deals with by restarting it rather than gracefully failing just the capture. Raise it (1024 MB has comfortable headroom) if that turns out to happen in practice; set `DISABLE_SCREENSHOTS=true` or `SCREENSHOT_PROVIDER_URL` instead if you'd rather not run Chromium at all.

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

The deployed URL has to be registered as a callback URL in Pocket ID before anyone can sign in.

Pushes to `main` deploy automatically through [.github/workflows/deploy.yml](.github/workflows/deploy.yml), which needs two secrets on the `production` environment:

| GitHub secret | |
| --- | --- |
| `FLY_API_TOKEN` | `fly tokens create deploy -x 8760h` |
| `FLY_APP_NAME` | your app's name, passed to `flyctl deploy --app` |

## Backups

```sh
wonky backup wonky-backup.tar.gz
```

This writes the database and the media directory to one archive. It reads the same `DB_PATH` and `MEDIA_DIR` as the server, and is safe to run while the server is up. Don't copy `wonky.db` by hand instead: recent writes may still be in `wonky.db-wal`.

**Keep the archive private.** It holds the private key behind the instance's fediverse identity. It does not hold `SESSION_PRIVATE_KEY` or any other secret from the environment, so keep those separately.

[.github/workflows/backup.yml](.github/workflows/backup.yml) does this every night on Fly.io and uploads the result to Backblaze B2 as `wonky/wonky-backup.tar.gz`. It overwrites the same file each time and relies on the bucket's own versioning for history. It can also be started by hand from the Actions tab. Besides the two deployment secrets above, it needs:

| GitHub secret | |
| --- | --- |
| `B2_ACCOUNT_ID` | the B2 application key's ID |
| `B2_ACCOUNT_KEY` | the B2 application key |
| `B2_BUCKET_NAME` | the bucket, which should be private |

### Restoring

Download the archive from B2, then unpack it beside the live data, swap it in and restart. `fly.toml` names no app, so add `--app` to each command or set `FLY_APP` first:

```sh
fly machine start
fly ssh sftp put wonky-backup.tar.gz /data/restore.tar.gz
fly ssh console --command "sh -c 'set -e; cd /data; mkdir restore old; tar -xzf restore.tar.gz -C restore; mv wonky.db* media old/; mv restore/* .'"
fly machine restart
```

The previous data is left in `/data/old`. Once the restored instance looks right, remove it with `fly ssh console --command "rm -r /data/old /data/restore /data/restore.tar.gz"`.

If the backup holds a different fediverse key from the database it replaces, other servers will reject signatures for a while; see [docs.md](docs.md#the-keypair-is-the-instances-identity).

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

## Screenshots

By default, every bookmark is rendered in a real, headless Chromium and a screenshot of its viewport is saved — the same browser engine a person would actually see the page in, no third-party account or API key required. This is why the container image ships Chromium rather than being a bare `scratch` binary, and why the Fly machine in `fly.toml` asks for more memory than the Go binary alone would need.

The browser never fetches a bookmark's URL directly: it is pointed at a small local proxy (`src/server/internal/safehttp/proxy.go`) that enforces the same no-private-addresses guard as every other outbound fetch Wonky makes, since a full browser does its own networking and cannot simply be handed a Go `DialContext`. `ENRICH_ALLOW_PRIVATE` governs this the same way it governs enrichment's ordinary fetches.

Set `SCREENSHOT_PROVIDER_URL` to use an external provider instead — useful if you would rather not run a browser at all, for example on a very small machine. It is a template: `{url}` is replaced with the percent-encoded bookmark URL, `{url_raw}` with the URL as it is, and `{key}` with `SCREENSHOT_API_KEY`. A template with no placeholder has the bookmark URL appended as a trailing path segment, which is the shape thum.io and similar services use:

```sh
SCREENSHOT_PROVIDER_URL=https://image.thum.io/get/width/1200
SCREENSHOT_PROVIDER_URL='https://api.screenshotone.com/take?access_key={key}&url={url}'
```

Set `DISABLE_SCREENSHOTS=true` to turn capture off altogether, Chromium and any provider alike — bookmarks save and federate normally, just without a thumbnail.

Today every bookmark is captured the same way, whatever it links to. The capturer is chosen by the bookmark's URL (`selectCapturer` in `src/server/internal/enrich/enrich.go`), which is deliberately where a future per-site strategy would hang — embedding a YouTube player instead of screenshotting it, reading a Mastodon post through its own API, and so on — without touching anything that calls it.

Images are cached under `MEDIA_DIR` and served at `/media/{id}.webp`. The path is fixed by the contract; the response carries whatever content type the capture actually produced (`image/png` for Chromium's own captures, whatever an external provider returned for those).

## Notes are Markdown

A note is the one piece of a bookmark you write yourself, so it is the one piece worth formatting: a list of what the page covers, a link to the related thing, a quote worth keeping. Notes are CommonMark with the GitHub extensions — tables, task lists, strikethrough, bare URLs becoming links — and a single newline is a line break, because a note is typed into a textarea where return means a new line.

**The API carries the source, never the HTML.** `notes` is what was typed, so an editor round-trips it unchanged, and nothing has to guess whether a string field is markup. Rendering happens at the edges instead, and there are two of them:

| Where | What renders it |
| --- | --- |
| The card in the interface | [src/ui/src/lib/markdown.ts](src/ui/src/lib/markdown.ts), marked and DOMPurify |
| `/feed.xml` and ActivityPub `content` | [src/server/internal/markdown](src/server/internal/markdown/markdown.go), goldmark |

A feed reader and a Mastodon timeline have no client to render for them, so the server has to; the interface is already holding the source, and rendering it in the browser keeps a round-trip out of an edit. The cost is a renderer in each language, and **two renderers must be made to agree** — they are configured deliberately alike, each commented pointing at the other, and the rules they share are these:

- Raw HTML in the source is escaped and shown as text, neither rendered nor dropped: somebody writing about `<details>` should see the word, not a gap.
- Images render as links. The Content-Security-Policy below allows images from this origin only — the same reason favicons are cached here rather than hotlinked — so a remote `<img>` in a note would be a broken picture that told its host who was reading.
- A link may point at `http`, `https`, `mailto` or somewhere on this instance. Anything else keeps its text and loses its link.

That last rule has a trap in it worth writing down. Markdown resolves HTML entity references in a link destination, so `[x](java&#115;cript:alert(1))` only *becomes* `javascript:` on the way out of the renderer. A scheme check made before that resolution sees a scheme-less relative URL, waves it through, and hands the browser a script. Both renderers escape first and inspect the result, and both have a test for that exact string.

Notes are written by whoever can log in, which is not a reason to trust them: they are read by everyone else, here and in timelines on servers that are not ours.

## Gemtext

Gemtext is part of the [Gemini protocol](https://geminiprotocol.net/docs/gemtext-specification.gmi). While Wonky doesn't support the Gemini protocol, it does provide the Gemtext of the bookmarks.

`/bookmarks.gmi` is the most recent bookmarks, as many as the RSS feed carries, written in [gemtext](https://geminiprotocol.net/docs/gemtext-specification.gmi), the page format of the Gemini protocol. `?tag=` narrows it.

## Search

`GET /api/bookmarks?q=` searches the URL, title, description, author, notes, tags and the extracted article text, through an FTS5 index. `?q=` and `?tag=` combine. Results come back in relevance order rather than by date, and each carries a `snippet` showing where the match was found — searching article bodies is hard to trust without being shown what matched.

**Anything may be typed in the box.** FTS5 has its own expression syntax, in which a stray quote, colon, asterisk, parenthesis or the words `AND`, `OR` and `NOT` are operators, so `C++ (or rust)` is a syntax error rather than a search. Every word is therefore wrapped as a quoted phrase, where FTS5 treats it as literal text. Words are required together and the last is prefix-matched, so results narrow as you type. A query with no letters or digits in it is ignored and you get the ordinary listing back.

Ranking is bm25, weighted by field: a title counts for ten, notes for six, tags five, description four, author three, the URL two, and article text one. Article text is weighted lowest because there is so much of it that an incidental mention would otherwise outrank a page actually about the subject. Notes are weighted high because they are the one field you wrote yourself.

A note is indexed as the text it renders to, not as its Markdown source. The source would put `**` in the index, where a stray asterisk could count as a word, would file a bookmark under the hostname of every link in its note, and would have `snippet()` quote the markup back at you. The reindex that runs inside every write transaction renders the note down to its words first.

### The snippet carries no markup

`snippet` is a list of plain-text runs, each flagged as part of the match or not. Concatenating them gives the excerpt; the client decides how to show the matching ones. The interface wraps them in `<mark>`.

It would have been easier to return `…<mark>write-ahead</mark> logging…` as a string, and that is what this did at first. It was the wrong call. The excerpt is built from the text of whatever page was bookmarked, so returning markup puts an escaping obligation on every consumer, and any consumer that forgets has an injection bug. Worse, the obligation is invisible: a string field gives no hint that it must be treated differently from `title` or `notes`.

Runs of plain text have no such obligation. There is nothing to sanitize, because nothing is ever markup:

```json
"snippet": [
  { "text": "…the classic reader-writer contention problem, which " },
  { "text": "write-ahead", "match": true },
  { "text": " " },
  { "text": "logging", "match": true },
  { "text": " turns into…" }
]
```

### Keeping the index honest

The index is a standalone FTS5 table rather than an external-content one. It draws text from three tables and `content=` can only name one, so the external-content form would need a view to point at. That works — a view over the three tables, with the index rebuilt from it — and is several times smaller, because a standalone table keeps its own copy of every article body in its `_content` shadow table. The copy is the trade accepted here: the index never depends on a view staying in step with it, and the disk it sits on grows on demand. It is kept in step from Go rather than by trigger — one `reindex` call inside the transaction of every write path, so the index commits or rolls back with the data it describes. Deleting a bookmark removes its row explicitly, since an FTS5 table takes no foreign key and would otherwise keep serving a bookmark that no longer exists.

## Licence

MIT. See [LICENSE](LICENSE).
