import { readStorage, writeStorage } from "../../kit/util";

// The ontology last opened in this browser, which /ontology, /explore and
// /ask open. Per workspace: ontology ids are the workspace's own.

const key = (ws: string) => "foundry.ontology.last.v1:" + ws;

/** The id of the ontology last opened in this browser, or "". */
export const lastOntology = (ws: string) => readStorage(key(ws));

export const rememberOntology = (ws: string, ontologyId: string) =>
  writeStorage(key(ws), ontologyId);
