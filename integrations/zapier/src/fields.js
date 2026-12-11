"use strict";

/** The ontology a step reads, from the connection's ontologies. */
const ontologyField = {
  key: "ontology_id",
  label: "Ontology",
  required: true,
  dynamic: "ontologies.id.name",
  helpText: "An ontology of the workspace this connection was approved for.",
};

module.exports = { ontologyField };
