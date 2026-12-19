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

### Phase 1 Table

```sql
CREATE TABLE bookmarks (
    id         TEXT PRIMARY KEY,           -- First 12 chars of SHA-256(url)
    url        TEXT NOT NULL UNIQUE,       -- Prevents duplicate entries
    metadata   TEXT NOT NULL DEFAULT '{}', -- JSON: title, description, screenshot_path, notes
    created_at TEXT NOT NULL               -- ISO-8601 UTC timestamp
);
