import { describe, expect, it } from "vitest";
import { formatTags, parseTags } from "./tags";

describe("parseTags", () => {
  it("splits on commas and trims each tag", () => {
    expect(parseTags("go,  svelte , rss")).toEqual(["go", "svelte", "rss"]);
  });

  it("drops blank entries", () => {
    expect(parseTags(" , go,,  ,rss, ")).toEqual(["go", "rss"]);
  });

  it("returns nothing for empty input", () => {
    expect(parseTags("")).toEqual([]);
    expect(parseTags("   ")).toEqual([]);
  });

  it("keeps spaces inside a tag", () => {
    expect(parseTags("web dev, go")).toEqual(["web dev", "go"]);
  });
});

describe("formatTags", () => {
  it("joins with a comma and a space", () => {
    expect(formatTags(["go", "svelte"])).toBe("go, svelte");
  });

  it("returns an empty string for no tags", () => {
    expect(formatTags([])).toBe("");
  });

  it("round-trips through parseTags", () => {
    const tags = ["go", "web dev", "rss"];
    expect(parseTags(formatTags(tags))).toEqual(tags);
  });
});
