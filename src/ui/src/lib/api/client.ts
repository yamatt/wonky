// A small typed client over the generated contract types. Every shape here
// comes from ../../../openapi.yaml via `npm run generate`; nothing is
// hand-written, so a change to the spec surfaces as a type error.
import type { components } from "./schema";

export type Bookmark = components["schemas"]["Bookmark"];
export type BookmarkPage = components["schemas"]["BookmarkPage"];
export type BookmarkCreate = components["schemas"]["BookmarkCreate"];
export type BookmarkUpdate = components["schemas"]["BookmarkUpdate"];
export type Session = components["schemas"]["Session"];
export type Tag = components["schemas"]["Tag"];
export type TagCount = components["schemas"]["TagCount"];
export type TagList = components["schemas"]["TagList"];
export type ApiError = components["schemas"]["Error"];
export type Federation = components["schemas"]["Federation"];
export type Site = components["schemas"]["Site"];

/** Thrown for any non-2xx response, carrying the contract's error shape. */
export class RequestFailed extends Error {
  readonly status: number;
  readonly detail?: string;

  constructor(status: number, body: ApiError | null) {
    super(body?.error ?? `request failed with status ${status}`);
    this.name = "RequestFailed";
    this.status = status;
    this.detail = body?.detail;
  }
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const response = await fetch(path, {
    // The session is an HttpOnly cookie; the Firefox extension sends it the
    // same way from its own origin.
    credentials: "include",
    ...init,
    headers: {
      Accept: "application/json",
      ...(init.body ? { "Content-Type": "application/json" } : {}),
      ...init.headers,
    },
  });

  if (!response.ok) {
    let body: ApiError | null = null;
    try {
      body = (await response.json()) as ApiError;
    } catch {
      // A proxy or crash can return something that is not our error shape.
    }
    throw new RequestFailed(response.status, body);
  }

  if (response.status === 204) {
    return undefined as T;
  }
  return (await response.json()) as T;
}

/** Options for a listing. `tag` and `q` combine, and both are optional. */
export interface ListOptions {
  limit: number;
  offset: number;
  tag?: string;
  /** Free text. Anything may be typed; the server treats it as plain words. */
  q?: string;
}

export function listBookmarks(opts: ListOptions): Promise<BookmarkPage> {
  const query = new URLSearchParams({
    limit: String(opts.limit),
    offset: String(opts.offset),
  });
  if (opts.tag) query.set("tag", opts.tag);
  if (opts.q) query.set("q", opts.q);
  return request<BookmarkPage>(`/api/bookmarks?${query}`);
}

export function listTags(): Promise<TagList> {
  return request<TagList>("/api/tags");
}

export function createBookmark(body: BookmarkCreate): Promise<Bookmark> {
  return request<Bookmark>("/api/bookmarks", {
    method: "POST",
    body: JSON.stringify(body),
  });
}

export function updateBookmark(id: string, body: BookmarkUpdate): Promise<Bookmark> {
  return request<Bookmark>(`/api/bookmarks/${encodeURIComponent(id)}`, {
    method: "PATCH",
    body: JSON.stringify(body),
  });
}

export function deleteBookmark(id: string): Promise<void> {
  return request<void>(`/api/bookmarks/${encodeURIComponent(id)}`, { method: "DELETE" });
}

export function getBookmark(id: string): Promise<Bookmark> {
  return request<Bookmark>(`/api/bookmarks/${encodeURIComponent(id)}`);
}

/** How this instance appears on the fediverse: the handle, and who follows. */
export function getFederation(): Promise<Federation> {
  return request<Federation>("/api/federation");
}

/** What the person running this instance has said it's for. */
export function getSite(): Promise<Site> {
  return request<Site>("/api/site");
}

export function getSession(): Promise<Session> {
  return request<Session>("/api/me");
}

export function logout(): Promise<void> {
  return request<void>("/auth/logout", { method: "POST" });
}

export function loginURL(next: string = window.location.pathname): string {
  return `/auth/login?next=${encodeURIComponent(next)}`;
}
