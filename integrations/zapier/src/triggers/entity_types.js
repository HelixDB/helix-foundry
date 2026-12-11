"use strict";

const { apiUrl } = require("../api");
const { ontologyField } = require("../fields");

// An agent bundle's types are its ontology.toml's [types.<Type>] tables
// (a bare or quoted key; [types.<Type>.<sub>] tables are parts of one).
const TYPE_TABLE =
  /^\s*\[\s*types\.(?:"([^"]+)"|([A-Za-z0-9_-]+))\s*\]\s*(?:#.*)?$/gm;

/** The schema's entity types: ontology.toml's, else a Definition v1's entities. */
const typesOf = (schema) => {
  if (typeof schema.ontology_toml === "string") {
    return [...schema.ontology_toml.matchAll(TYPE_TABLE)].map(
      (m) => m[1] || m[2],
    );
  }
  const entities = schema.definition && schema.definition.entities;
  if (Array.isArray(entities)) {
    return entities
      .map((e) => e && e.name)
      .filter((name) => typeof name === "string");
  }
  return entities && typeof entities === "object" ? Object.keys(entities) : [];
};

const perform = async (z, bundle) => {
  const ontology = encodeURIComponent(bundle.inputData.ontology_id);
  const response = await z.request({
    url: apiUrl(`/v1/ontologies/${ontology}/schema`),
  });
  return [...new Set(typesOf(response.data))].map((type) => ({
    id: type,
    name: type,
  }));
};

module.exports = {
  key: "entity_types",
  noun: "Entity Type",
  display: {
    label: "List Entity Types",
    description: "Lists an ontology's entity types, for dropdowns.",
    hidden: true,
  },
  operation: {
    inputFields: [ontologyField],
    perform,
    sample: { id: "Customer", name: "Customer" },
  },
};
