import type { Json } from "./findings-api";

// The VC fixture's planted variants as a hunt's pending list shows them (the goal's `hunt.variants`): V7 adds the
// synonym value "Developer Tools" to a sector condition, V6 adds an alternative walking `founded`.
export const PLANTED_VARIANTS = ["V7", "V6"] as const;
export type PlantedVariant = (typeof PLANTED_VARIANTS)[number];

const marks: Record<PlantedVariant, string> = {
  V7: "Developer Tools",
  V6: '"founded"',
};

// nextPlanted is the first pending variant, in the order the hunter proposed them (most new subjects first), that adds a
// planted change the criteria do not hold and that is not confirmed yet. A variant's criteria are the confirmed ones with
// its change, so what it adds is what the current criteria lack. Confirming moves the criteria's revision and drops the
// other suggestions (plan §6: a confirm is refused once the revision moved), so the caller confirms this one and asks the
// hunter again for the next: a change the criteria then have no room for (they hold at most 16 queries) is refused by the
// hunter and never appears, and the caller stops there.
export function nextPlanted(
  pending: Json[],
  criteriaJson: string,
  confirmed: string[],
): { id: PlantedVariant; variant: Json } | undefined {
  for (const variant of pending) {
    for (const id of PLANTED_VARIANTS) {
      if (confirmed.includes(id) || criteriaJson.includes(marks[id])) continue;
      if (variant.criteriaJson?.includes(marks[id])) return { id, variant };
    }
  }
  return undefined;
}
