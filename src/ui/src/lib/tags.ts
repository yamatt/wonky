/**
 * Tags are typed as a comma-separated list and normalized by the server, so
 * these helpers only need to split and join tidily. Anything the server
 * rejects or rewrites comes back in the response and replaces what was typed.
 */

/** Split a comma-separated input into tags, dropping blanks. */
export function parseTags(input: string): string[] {
  return input
    .split(",")
    .map((tag) => tag.trim())
    .filter((tag) => tag.length > 0);
}

/** Render tags back into the comma-separated form the inputs use. */
export function formatTags(tags: string[]): string {
  return tags.join(", ");
}
