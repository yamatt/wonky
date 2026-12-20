import { describe, expect, it } from "vitest";
import { domainOf, formatDate, formatDateTime, readingTime, WORDS_PER_MINUTE } from "./format";

describe("domainOf", () => {
  it("returns the host of a URL", () => {
    expect(domainOf("https://example.com/a/b?c=d")).toBe("example.com");
  });

  it("drops a leading www.", () => {
    expect(domainOf("https://www.example.com/")).toBe("example.com");
  });

  it("keeps other subdomains", () => {
    expect(domainOf("https://blog.example.com/")).toBe("blog.example.com");
  });

  it("only strips www. at the start", () => {
    expect(domainOf("https://notwww.example.com/")).toBe("notwww.example.com");
  });

  it("keeps a non-default port", () => {
    expect(domainOf("http://localhost:8080/x")).toBe("localhost:8080");
  });

  it("returns the input unchanged when it is not a URL", () => {
    expect(domainOf("not a url")).toBe("not a url");
  });
});

describe("formatDate", () => {
  it("formats a valid timestamp", () => {
    const out = formatDate("2026-12-19T14:32:00Z");
    expect(out).not.toBe("");
    expect(out).toContain("2026");
  });

  it("returns an empty string for an invalid timestamp", () => {
    expect(formatDate("not a date")).toBe("");
    expect(formatDate("")).toBe("");
  });
});

describe("formatDateTime", () => {
  it("formats a valid timestamp", () => {
    expect(formatDateTime("2026-12-19T14:32:00Z")).toContain("2026");
  });

  it("returns an empty string for an invalid timestamp", () => {
    expect(formatDateTime("nope")).toBe("");
  });
});

describe("readingTime", () => {
  it("is empty when the length is unknown", () => {
    expect(readingTime(undefined)).toBe("");
    expect(readingTime(null)).toBe("");
    expect(readingTime(0)).toBe("");
    expect(readingTime(-5)).toBe("");
    expect(readingTime(Number.NaN)).toBe("");
  });

  it("is never less than a minute", () => {
    expect(readingTime(1)).toBe("1 min read");
    expect(readingTime(50)).toBe("1 min read");
  });

  it("rounds to the nearest minute", () => {
    expect(readingTime(WORDS_PER_MINUTE * 4)).toBe("4 min read");
    expect(readingTime(WORDS_PER_MINUTE * 4.4)).toBe("4 min read");
    expect(readingTime(WORDS_PER_MINUTE * 4.6)).toBe("5 min read");
  });

  it("handles long reads", () => {
    expect(readingTime(WORDS_PER_MINUTE * 60)).toBe("60 min read");
  });
});
