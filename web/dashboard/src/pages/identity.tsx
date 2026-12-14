import type { CSSProperties } from "react";
import type { Definition } from "../api";

export type Level = "full" | "alias" | "hidden";
export const levels: Level[] = ["full", "alias", "hidden"];

/** The colour of a party by its order in the policy, as in the widget. */
export function partyStyle(def: Pick<Definition, "parties"> | undefined, party: string): CSSProperties {
  const i = Math.max(0, def?.parties?.findIndex((p) => p.name === party) ?? 0) % 8;
  return { color: `var(--party-${i})` };
}

export function partyLabel(def: Pick<Definition, "parties"> | undefined, party: string): string {
  return def?.parties?.find((p) => p.name === party)?.label ?? party;
}

/** A party label in its colour. */
export function PartyTag({ def, party }: { def?: Pick<Definition, "parties">; party?: string }) {
  if (!party) return null;
  return (
    <span className="party" style={partyStyle(def, party)}>
      {partyLabel(def, party)}
    </span>
  );
}

export function initials(name: string): string {
  const w = name.trim().split(/\s+/).filter(Boolean);
  return ((w.length > 1 ? (w[0]?.[0] ?? "") + (w[1]?.[0] ?? "") : name.slice(0, 2)) || "?").toUpperCase();
}

/** The avatar shape of a level: circle, rounded square or dashed circle. It never loads an image. */
export function Avatar({ name, level }: { name: string; level?: string }) {
  if (level === "hidden") {
    return (
      <span className="av hidden" aria-hidden="true">
        ?
      </span>
    );
  }
  return (
    <span className={level === "alias" ? "av alias" : "av"} aria-hidden="true">
      {initials(name)}
    </span>
  );
}
