import { afterEach, describe, expect, it, vi } from "vitest";
import { RequestFailed, deleteBookmark, getBookmark, listBookmarks, loginURL } from "./client";

// request() is not exported, but every call above goes through it, so its
// behaviour is tested through them: the credentials/header shape it builds,
// how it turns a non-2xx response into RequestFailed, and how it treats a
// body that is not JSON or a 204 with none at all.

function jsonResponse(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("request", () => {
  it("sends credentials and an Accept header on a plain GET", async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse(200, { id: "abc" }));
    vi.stubGlobal("fetch", fetchMock);

    await getBookmark("abc");

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe("/api/bookmarks/abc");
    expect(init.credentials).toBe("include");
    expect(init.headers.Accept).toBe("application/json");
    // No body on a GET, so no Content-Type was invented for one.
    expect(init.headers["Content-Type"]).toBeUndefined();
  });

  it("returns the parsed body on a 2xx response", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse(200, { id: "abc", url: "https://x" })));
    await expect(getBookmark("abc")).resolves.toEqual({ id: "abc", url: "https://x" });
  });

  it("returns undefined for a 204 without trying to parse a body", async () => {
    const response = new Response(null, { status: 204 });
    // A 204 has no body; parsing one would throw on the empty string.
    const jsonSpy = vi.spyOn(response, "json");
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response));

    await expect(deleteBookmark("abc")).resolves.toBeUndefined();
    expect(jsonSpy).not.toHaveBeenCalled();
  });

  it("throws RequestFailed carrying the contract's error shape on a non-2xx response", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(jsonResponse(422, { error: "invalid", detail: "url is required" })),
    );

    const failure = await getBookmark("abc").catch((e) => e);
    expect(failure).toBeInstanceOf(RequestFailed);
    expect((failure as RequestFailed).status).toBe(422);
    expect((failure as RequestFailed).detail).toBe("url is required");
    expect((failure as RequestFailed).message).toBe("invalid");
  });

  it("still throws RequestFailed when the error response is not JSON", async () => {
    // A proxy or a crash can hand back something that is not the contract's
    // error shape at all — this must not throw a different, confusing error
    // out of the JSON parse itself.
    const response = new Response("<html>502 Bad Gateway</html>", {
      status: 502,
      headers: { "Content-Type": "text/html" },
    });
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response));

    const failure = await getBookmark("abc").catch((e) => e);
    expect(failure).toBeInstanceOf(RequestFailed);
    expect((failure as RequestFailed).status).toBe(502);
    expect((failure as RequestFailed).detail).toBeUndefined();
    expect((failure as RequestFailed).message).toBe("request failed with status 502");
  });

  it("sets a Content-Type only when a body is actually sent", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetchMock);

    await deleteBookmark("abc");

    const [, init] = fetchMock.mock.calls[0];
    expect(init.method).toBe("DELETE");
    expect(init.headers["Content-Type"]).toBeUndefined();
  });
});

describe("loginURL", () => {
  it("percent-encodes the next path", () => {
    expect(loginURL("/search?q=go lang")).toBe(
      "/auth/login?next=%2Fsearch%3Fq%3Dgo%20lang",
    );
  });
});

describe("listBookmarks", () => {
  it("only sets tag and q when they are given", async () => {
    // A fresh Response each call: a Response's body can only be read once,
    // and this test calls fetch twice.
    const fetchMock = vi.fn().mockImplementation(() => jsonResponse(200, { items: [], total: 0 }));
    vi.stubGlobal("fetch", fetchMock);

    await listBookmarks({ limit: 20, offset: 0 });
    let url = new URL(fetchMock.mock.calls[0][0] as string, "http://localhost");
    expect(url.searchParams.has("tag")).toBe(false);
    expect(url.searchParams.has("q")).toBe(false);

    await listBookmarks({ limit: 20, offset: 0, tag: "go", q: "svelte" });
    url = new URL(fetchMock.mock.calls[1][0] as string, "http://localhost");
    expect(url.searchParams.get("tag")).toBe("go");
    expect(url.searchParams.get("q")).toBe("svelte");
  });
});
