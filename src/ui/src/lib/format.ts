/** The host of a URL, without a leading www., for display on a card. */
export function domainOf(raw: string): string {
  try {
    return new URL(raw).host.replace(/^www\./, "");
  } catch {
    return raw;
  }
}

/** A short absolute date and time, e.g. "19 Dec 2026, 14:32". */
export function formatDate(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

/** Full timestamp, for the title attribute. */
export function formatDateTime(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString();
}

/**
 * Words a minute for the reading-time estimate: the average silent reading
 * speed for non-fiction found across studies of adult readers (Brysbaert,
 * 2019). An estimate for a typical reader, not a promise to any one of them.
 */
export const WORDS_PER_MINUTE = 238;

/**
 * An approximate reading time for an article of the given length, e.g.
 * "4 min read". Never less than a minute, since "0 min" reads as nothing to
 * read. Empty when the length is unknown.
 */
export function readingTime(words: number | undefined | null): string {
  if (!words || !Number.isFinite(words) || words <= 0) return "";
  const minutes = Math.max(1, Math.round(words / WORDS_PER_MINUTE));
  return `${minutes} min read`;
}
