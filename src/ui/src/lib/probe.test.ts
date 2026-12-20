import { it } from "vitest";
import { readFileSync, writeFileSync } from "node:fs";
import { renderNotes } from "./markdown";

it("dumps", () => {
  const sources: string[] = JSON.parse(
    readFileSync("/tmp/claude-1000/s/351244752218/scratchpad/sources.json", "utf8"),
  );
  const out = sources.map((s) => ({ source: s, html: renderNotes(s) }));
  writeFileSync(
    "/tmp/claude-1000/s/351244752218/scratchpad/ts-out.json",
    JSON.stringify(out, null, 2),
  );
});
