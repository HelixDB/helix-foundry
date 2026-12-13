"use strict";

const { apiUrl } = require("../api");
const { ontologyField } = require("../fields");

// The best matches a search returns; Zapier uses the first.
const LIMIT = 10;

const perform = async (z, bundle) => {
  const { ontology_id: ontologyId, type, text } = bundle.inputData;
  const response = await z.request({
    url: apiUrl(`/v1/ontologies/${encodeURIComponent(ontologyId)}/reads`),
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: {
      reads: [
        {
          query: {
            start: { type, text },
            return: { rows: { columns: [{ at: 0 }], limit: LIMIT } },
          },
        },
      ],
    },
  });
  const { load_id: loadId, result } = response.data;
  const outcome = result.results[0];
  if (outcome.error) {
    throw new z.errors.Error(outcome.error.message, outcome.error.code, 400);
  }
  const rows = (outcome.ok.result && outcome.ok.result.rows) || [];
  return rows.map(({ cells: [entity] }) => ({
    id: entity.id,
    type: entity.type,
    name: entity.name,
    ontology_id: ontologyId,
    load_id: loadId,
  }));
};

module.exports = {
  key: "find_entity",
  noun: "Entity",
  display: {
    label: "Find Entity",
    description:
      "Finds an entity of an ontology by its name, key or identifiers, best match first.",
  },
  operation: {
    inputFields: [
      ontologyField,
      {
        key: "type",
        label: "Entity Type",
        required: true,
        dynamic: "entity_types.id.name",
        altersDynamicFields: false,
      },
      {
        key: "text",
        label: "Search For",
        required: true,
        helpText:
          "A name, key or identifier, such as a company's name or an email address. At most 256 bytes.",
      },
    ],
    perform,
    sample: {
      id: "sacme.example.com",
      type: "Customer",
      name: "Acme",
      ontology_id: "ont_01JZ7Q",
      load_id: "job_01JZ7R",
    },
    outputFields: [
      { key: "id", label: "Entity ID" },
      { key: "type", label: "Entity Type" },
      { key: "name", label: "Name" },
      { key: "ontology_id", label: "Ontology ID" },
      { key: "load_id", label: "Load ID" },
    ],
  },
};
