// Rendering the Markdown someone writes in a bookmark's note.
//
// The API carries notes as the Markdown source, exactly as it was typed, so
// this is where the browser turns them into HTML. The server has a renderer of
// its own (src/server/internal/markdown) for the RSS feed and for federated
// posts, which do not run a browser; the two are deliberately configured to
// agree, and the comments in each point at the other. A note should not mean
// one thing in a card and another in a feed reader.
//
// Matching that renderer here means:
//
//   - GitHub-flavoured Markdown, so a table, a task list, a strikethrough or a
//     bare URL behaves as people expect from every other comment box.
//   - Hard wraps: a note is typed into a textarea, where return means a new
//     line rather than a paragraph awaiting rewrapping.
//   - Raw HTML in the source is shown as the text it looks like, escaped,
//     rather than passed through as markup: somebody writing about `<details>`
//     in a note should not watch the word disappear.
//   - Images render as links, because the Content-Security-Policy allows
//     images from this origin only — the same reason favicons are cached here
//     rather than hotlinked — so a remote <img> would show a broken picture
//     and tell its host who is reading.
//   - Headings render as ordinary paragraphs. A note is a remark on somebody
//     else's page and the site description is a line or two, so neither has
//     sections of its own, and a heading in one would interrupt the outline
//     that people using a screen reader navigate the page by.
//   - Links may only go somewhere a link can sensibly go: http, https, mailto
//     or somewhere on this instance.
import { Marked, Renderer, type Tokens } from "marked";
import DOMPurify from "dompurify";

/** Schemes a note may link to. Anything else is not a navigation. */
const allowedSchemes = new Set(["http:", "https:", "mailto:"]);

/** A URL scheme at the start of a destination, if it has one at all. */
const schemePattern = /^([a-z][a-z0-9+.-]*):/i;

/**
 * decodeEntities resolves HTML entity references in a link destination.
 *
 * This runs before the scheme is inspected, and the order is the point:
 * `java&#115;cript:alert(1)` only becomes recognisable as `javascript:` once
 * the entity is resolved. Check first and it reads as a scheme-less relative
 * URL, passes, and reaches the browser as script. Assigning to innerHTML is
 * safe here because a textarea holds text: markup inside one is not parsed as
 * markup, which is what makes it a decoder rather than a liability.
 */
function decodeEntities(value: string): string {
  const box = document.createElement("textarea");
  box.innerHTML = value;
  return box.value;
}

/**
 * safeHref returns a destination that may be linked to, and whether following
 * it leaves this instance, or null when it may not be linked at all.
 */
function safeHref(raw: string | null | undefined): { href: string; external: boolean } | null {
  const href = decodeEntities((raw ?? "").trim());
  if (href === "") {
    return null;
  }
  const scheme = schemePattern.exec(href);
  if (scheme === null) {
    // No scheme is a relative URL or a bare fragment, which stays on this
    // instance — unless it is protocol-relative, which does not.
    return { href, external: href.startsWith("//") };
  }
  if (!allowedSchemes.has(scheme[1].toLowerCase() + ":")) {
    return null;
  }
  return { href, external: true };
}

/** attribute renders one HTML attribute, escaped. */
function attribute(name: string, value: string): string {
  return ` ${name}="${escapeHTML(value)}"`;
}

/** escapeHTML escapes a string for use as text or in a quoted attribute. */
function escapeHTML(value: string): string {
  return value
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;");
}

/**
 * linkAttributes marks up a link that leaves this instance: no endorsement for
 * search engines, no window handle or referrer for the page at the other end,
 * and a tab of its own so a reader does not lose their place in the list. The
 * page holds the words "Opens in a new tab" under the id it is described by.
 */
function linkAttributes(external: boolean): string {
  return external ? ` rel="nofollow noopener noreferrer" target="_blank" aria-describedby="new-tab"` : "";
}

const md = new Marked({
  gfm: true,
  breaks: true,
  renderer: {
    link(this: { parser: { parseInline(tokens: Tokens.Generic[]): string } }, token: Tokens.Link) {
      const text = this.parser.parseInline(token.tokens);
      const target = safeHref(token.href);
      if (target === null) {
        // The text stays, so the sentence still reads; only the link is gone.
        return text;
      }
      const title = token.title ? attribute("title", token.title) : "";
      return `<a${attribute("href", target.href)}${title}${linkAttributes(target.external)}>${text}</a>`;
    },

    image(token: Tokens.Image) {
      const label = token.text.trim() === "" ? "image" : token.text;
      const target = safeHref(token.href);
      if (target === null) {
        return escapeHTML(label);
      }
      return `<a${attribute("href", target.href)}${linkAttributes(target.external)}>${escapeHTML(label)}</a>`;
    },

    heading(this: { parser: { parseInline(tokens: Tokens.Generic[]): string } }, token: Tokens.Heading) {
      return `<p>${this.parser.parseInline(token.tokens)}</p>\n`;
    },

    // A code block or table can be wider than the card and scroll sideways.
    // Not every browser lets the keyboard scroll one unless it can be focused.
    code(token: Tokens.Code) {
      return Renderer.prototype.code.call(this, token).replace("<pre>", '<pre tabindex="0">');
    },
    table(token: Tokens.Table) {
      return Renderer.prototype.table.call(this, token).replace("<table>", '<table tabindex="0">');
    },

    // The box is the only thing that says whether an item is done, so it needs
    // a name. It cannot be ticked here, only read.
    checkbox(token: Tokens.Checkbox) {
      const [label, checked] = token.checked ? ["Done", " checked"] : ["To do", ""];
      return `<input type="checkbox" disabled${checked} aria-label="${label}"> `;
    },

    // Raw HTML in the source, block and inline alike, becomes the text it
    // looks like. The server's renderer does the same; neither is a place to
    // host someone's markup, and neither should eat their words either.
    html(token: Tokens.HTML | Tokens.Tag) {
      return escapeHTML(token.text);
    },
  },
});

/**
 * The elements and attributes a rendered note may contain: what the two
 * renderers between them produce, and nothing else. An allowlist written out
 * here rather than left to DOMPurify's defaults, so that adding a Markdown
 * feature is a decision taken in this file.
 */
const sanitizeOptions = {
  ALLOWED_TAGS: [
    "p", "br", "hr",
    "strong", "em", "del", "code", "pre", "blockquote",
    "ul", "ol", "li", "input",
    "table", "thead", "tbody", "tr", "th", "td",
    "a",
  ],
  ALLOWED_ATTR: [
    "href", "title", "rel", "target", "class", "align", "type", "checked", "disabled",
    "tabindex", "aria-label", "aria-describedby",
  ],
  ALLOW_DATA_ATTR: false,
  ALLOW_ARIA_ATTR: false,
};

/**
 * renderNotes turns a note's Markdown into HTML ready for {@html}.
 *
 * The renderer above already refuses what a browser should not be handed, so
 * the sanitizer is a second pair of hands rather than the only one: a Markdown
 * library is a large thing to make the single line of defence, and a bookmark
 * is read by people who did not write it.
 */
export function renderNotes(source: string): string {
  if (source.trim() === "") {
    return "";
  }
  const html = md.parse(source, { async: false });
  return DOMPurify.sanitize(html, sanitizeOptions);
}
