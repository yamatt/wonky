import { describe, expect, it } from "vitest";
import { renderNotes } from "./markdown";

/** Parse rendered HTML so assertions can inspect elements, not strings. */
function dom(html: string): HTMLElement {
  const root = document.createElement("div");
  root.innerHTML = html;
  return root;
}

describe("renderNotes: basics", () => {
  it("returns an empty string for an empty or blank note", () => {
    expect(renderNotes("")).toBe("");
    expect(renderNotes("  \n\t ")).toBe("");
  });

  it("renders emphasis and paragraphs", () => {
    const root = dom(renderNotes("Some **bold** and _italic_ text"));
    expect(root.querySelector("p strong")?.textContent).toBe("bold");
    expect(root.querySelector("p em")?.textContent).toBe("italic");
  });

  it("treats a single newline as a line break", () => {
    const root = dom(renderNotes("first\nsecond"));
    expect(root.querySelectorAll("p")).toHaveLength(1);
    expect(root.querySelector("p br")).not.toBeNull();
  });

  it("renders lists, quotes and code", () => {
    const root = dom(
      renderNotes("- one\n- two\n\n> quoted\n\n```\ncode()\n```"),
    );
    expect(root.querySelectorAll("ul li")).toHaveLength(2);
    expect(root.querySelector("blockquote")?.textContent).toContain("quoted");
    expect(root.querySelector("pre code")?.textContent).toContain("code()");
  });

  it("renders headings as paragraphs, keeping their words", () => {
    const root = dom(renderNotes("# One *big*\n\nTwo\n---\ntext"));
    expect(root.querySelector("h1, h2, h3, h4, h5, h6")).toBeNull();
    expect([...root.querySelectorAll("p")].map((p) => p.textContent)).toEqual(["One big", "Two", "text"]);
    expect(root.querySelector("p em")?.textContent).toBe("big");
  });
});

describe("renderNotes: GitHub-flavoured Markdown", () => {
  it("renders strikethrough", () => {
    expect(dom(renderNotes("~~gone~~")).querySelector("del")?.textContent).toBe("gone");
  });

  it("renders tables", () => {
    const root = dom(renderNotes("| a | b |\n|---|---|\n| 1 | 2 |"));
    expect(root.querySelectorAll("table th")).toHaveLength(2);
    expect(root.querySelectorAll("table td")).toHaveLength(2);
  });

  it("lets the keyboard reach what may need scrolling sideways", () => {
    const root = dom(renderNotes("```js\ncode()\n```\n\n| a |\n|---|\n| 1 |"));
    expect(root.querySelector("pre")?.getAttribute("tabindex")).toBe("0");
    expect(root.querySelector("pre code")?.className).toBe("language-js");
    expect(root.querySelector("table")?.getAttribute("tabindex")).toBe("0");
  });

  it("renders task lists as disabled checkboxes", () => {
    const root = dom(renderNotes("- [x] done\n- [ ] todo"));
    const boxes = root.querySelectorAll<HTMLInputElement>("input[type=checkbox]");
    expect(boxes).toHaveLength(2);
    expect(boxes[0].checked).toBe(true);
    expect(boxes[1].checked).toBe(false);
    expect([...boxes].every((b) => b.disabled)).toBe(true);
    expect([...boxes].map((b) => b.getAttribute("aria-label"))).toEqual(["Done", "To do"]);
  });

  it("links bare URLs", () => {
    const a = dom(renderNotes("see https://example.com/page")).querySelector("a");
    expect(a?.getAttribute("href")).toBe("https://example.com/page");
  });
});

describe("renderNotes: links", () => {
  it("marks external links as nofollow, noopener and in a new tab", () => {
    const a = dom(renderNotes("[site](https://example.com)")).querySelector("a")!;
    expect(a.getAttribute("href")).toBe("https://example.com");
    expect(a.getAttribute("rel")).toBe("nofollow noopener noreferrer");
    expect(a.getAttribute("target")).toBe("_blank");
  });

  it("keeps mailto links", () => {
    const a = dom(renderNotes("[mail](mailto:a@example.com)")).querySelector("a");
    expect(a?.getAttribute("href")).toBe("mailto:a@example.com");
  });

  it("leaves relative links on this instance without new-tab attributes", () => {
    const a = dom(renderNotes("[tag](/tags/go)")).querySelector("a")!;
    expect(a.getAttribute("href")).toBe("/tags/go");
    expect(a.hasAttribute("target")).toBe(false);
    expect(a.hasAttribute("rel")).toBe(false);
  });

  it("treats protocol-relative links as external", () => {
    const a = dom(renderNotes("[x](//example.com/a)")).querySelector("a")!;
    expect(a.getAttribute("target")).toBe("_blank");
  });

  it("keeps a link title", () => {
    const a = dom(renderNotes('[x](https://example.com "Hello")')).querySelector("a");
    expect(a?.getAttribute("title")).toBe("Hello");
  });
});

describe("renderNotes: unsafe input", () => {
  const unsafeHrefs = [
    "javascript:alert(1)",
    "JavaScript:alert(1)",
    "java&#115;cript:alert(1)",
    "&#106;avascript:alert(1)",
    "data:text/html,<script>alert(1)</script>",
    "vbscript:msgbox(1)",
  ];

  for (const href of unsafeHrefs) {
    it(`drops the link but keeps the text for ${href}`, () => {
      const root = dom(renderNotes(`[click me](${href})`));
      expect(root.querySelector("a")).toBeNull();
      expect(root.textContent).toContain("click me");
    });
  }

  it("does not link an empty destination", () => {
    expect(dom(renderNotes("[empty]()")).querySelector("a")).toBeNull();
  });

  it("escapes raw HTML blocks as visible text", () => {
    const html = renderNotes("<script>alert(1)</script>");
    const root = dom(html);
    expect(root.querySelector("script")).toBeNull();
    expect(root.textContent).toContain("<script>alert(1)</script>");
  });

  it("escapes inline HTML as visible text", () => {
    const root = dom(renderNotes("about <details> and <img src=x onerror=alert(1)>"));
    expect(root.querySelector("details")).toBeNull();
    expect(root.querySelector("img")).toBeNull();
    expect(root.textContent).toContain("<details>");
  });

  it("escapes quotes in link attributes", () => {
    const root = dom(renderNotes('[x](https://example.com "a\\" onmouseover=\\"alert(1)")'));
    const a = root.querySelector("a");
    expect(a?.hasAttribute("onmouseover")).toBe(false);
  });

  it("never emits event handler attributes", () => {
    const root = dom(
      renderNotes('[x](https://example.com)\n\n<div onclick="alert(1)">hi</div>'),
    );
    const handlers = [...root.querySelectorAll("*")].flatMap((el) =>
      [...el.attributes].filter((attr) => attr.name.toLowerCase().startsWith("on")),
    );
    expect(handlers).toEqual([]);
    expect(root.querySelector("div")).toBeNull();
  });
});

describe("renderNotes: images", () => {
  it("renders an image as a link labelled with its alt text", () => {
    const root = dom(renderNotes("![a cat](https://example.com/cat.png)"));
    expect(root.querySelector("img")).toBeNull();
    const a = root.querySelector("a")!;
    expect(a.getAttribute("href")).toBe("https://example.com/cat.png");
    expect(a.textContent).toBe("a cat");
    expect(a.getAttribute("target")).toBe("_blank");
  });

  it('labels an image with no alt text "image"', () => {
    expect(dom(renderNotes("![](https://example.com/x.png)")).querySelector("a")?.textContent).toBe(
      "image",
    );
  });

  it("shows only the label for an image with an unsafe source", () => {
    const root = dom(renderNotes("![pic](javascript:alert(1))"));
    expect(root.querySelector("a")).toBeNull();
    expect(root.querySelector("img")).toBeNull();
    expect(root.textContent).toContain("pic");
  });
});
