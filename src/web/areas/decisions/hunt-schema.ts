import type { OntologyVersion } from "../../../shared/wfe";
import { versionFormat } from "../ontology/format";
import { readAgentBundle } from "../ontology/model";
import { propKind, type HuntSchema } from "./hunt-builder";

/**
 * What the criteria builder needs of an ontology's version: its types with
 * their props (as kinds) and identifiers, and its links. A version that
 * isn't an agent bundle, or whose ontology doesn't read, has none: the
 * builder offers nothing to build from.
 *
 * @example
 * huntSchemaOf(null).types.size; // 0
 */
export function huntSchemaOf(
  version: OntologyVersion | null | undefined,
): HuntSchema {
  const none: HuntSchema = { types: new Map(), links: [] };
  if (!version || versionFormat(version) !== "agent_bundle") return none;
  const o = readAgentBundle(version.definition).ontology;
  if (!o.ok) return none;
  return {
    types: new Map(
      o.value.types.map((t) => [
        t.name,
        {
          props: new Map(t.props.map((p) => [p.name, propKind(p.type)])),
          identifiers: t.identifiers.map((i) => i.prop),
        },
      ]),
    ),
    links: o.value.links.map((l) => ({ name: l.name, from: l.from, to: l.to })),
  };
}

/** The competency questions of a version, for a new goal to start from. */
export function versionQuestions(
  version: OntologyVersion | null | undefined,
): string[] {
  if (!version || versionFormat(version) !== "agent_bundle") return [];
  return readAgentBundle(version.definition).questions.map((q) => q.text);
}
