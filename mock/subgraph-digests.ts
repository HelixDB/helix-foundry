import { createHash } from "node:crypto";
import { parse } from "smol-toml";
import { isRecord } from "../src/shared/json";
import * as subgraphs from "../src/web/areas/ontology/subgraphs";

// The mock's stand-in for the engine's subgraph digests (contract 4.49.0,
// the draft view's `subgraphs[].digest`): "sha256:" and the hex SHA-256 of
// a subgraph's description, its own items (types, links, relations, rules,
// constraints, mappings, routes and enrichments it homes), each without its
// `subgraph` key and sorted by id, and the exported types of every
// subgraph it uses. Its name is left out, so a rename keeps a
// verification, and a change to what it reads of another (a used export)
// changes it, as the engine's does. The bytes differ from the engine's: the
// site only compares digests, never computes them.

/** Keys sorted all the way down, so equal tables hash alike. */
function canonical(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonical);
  if (!isRecord(value)) return value;
  return Object.fromEntries(
    Object.keys(value)
      .sort()
      .map((k) => [k, canonical(value[k])]),
  );
}

const tables = (raw: unknown): Map<string, Record<string, unknown>> =>
  new Map(
    isRecord(raw)
      ? Object.entries(raw).flatMap(([name, t]) => {
          if (!isRecord(t)) return [];
          const { subgraph: _home, ...rest } = t;
          return [[name, rest] as [string, Record<string, unknown>]];
        })
      : [],
  );

const parsed = (text: string): Record<string, unknown> => {
  try {
    return parse(text);
  } catch {
    return {};
  }
};

/**
 * Each subgraph's digest of a version's two files, by name; none for a
 * version that declares no subgraph.
 *
 * @example
 * subgraphDigests("[types.A]\n", "").size; // 0
 */
export function subgraphDigests(
  ontologyToml: string,
  mappingsToml: string,
): Map<string, string> {
  const layout = subgraphs.layoutOf(ontologyToml, mappingsToml);
  if (layout.kind === "whole") return new Map();
  const o = parsed(ontologyToml),
    m = parsed(mappingsToml);
  const kinds = [
    ["type", tables(o.types), layout.homes.types],
    ["link", tables(o.links), layout.homes.links],
    ["relation", tables(o.relations), layout.homes.relations],
    ["rule", tables(o.rules), layout.homes.rules],
    ["constraint", tables(o.constraints), layout.homes.constraints],
    ["mapping", tables(m.mappings), layout.homes.mappings],
    ["route", tables(m.extractions), layout.homes.routes],
    ["enrichment", tables(m.enrichments), layout.homes.enrichments],
  ] as const;
  const types = kinds[0][1];
  const byName = new Map(layout.subgraphs.map((s) => [s.name, s]));
  return new Map(
    layout.subgraphs.map((s) => {
      const items = kinds
        .flatMap(([kind, items, homes]) =>
          [...items]
            .filter(([name]) => homes.get(name) === s.name)
            .map(([name, t]) => [`${kind}.${name}`, canonical(t)] as const),
        )
        .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
      const reads = s.uses
        .flatMap((u) => byName.get(u)?.exports ?? [])
        .filter((t, i, all) => all.indexOf(t) === i)
        .sort()
        .map((t) => [`type.${t}`, canonical(types.get(t) ?? null)] as const);
      const text = JSON.stringify({
        description: s.description,
        items,
        interface: reads,
      });
      return [
        s.name,
        "sha256:" + createHash("sha256").update(text).digest("hex"),
      ];
    }),
  );
}
