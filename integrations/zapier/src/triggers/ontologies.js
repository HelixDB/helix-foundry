"use strict";

const { apiUrl } = require("../api");

// At most this many pages of ontologies fill the dropdown: a workspace's
// ontologies are few, and a dropdown never pages the API forever.
const MAX_PAGES = 5;

const perform = async (z) => {
  const ontologies = [];
  let token = "";
  for (let page = 0; page < MAX_PAGES; page++) {
    const response = await z.request({
      url: apiUrl("/v1/ontologies"),
      params: token ? { page_token: token } : {},
    });
    const body = response.data;
    ontologies.push(...body.ontologies);
    token = body.next_page_token || "";
    if (!token) break;
  }
  return ontologies.map((o) => ({
    id: o.id,
    name: o.name,
    database_name: o.database_name || "",
    workspace_id: o.workspace_id,
  }));
};

module.exports = {
  key: "ontologies",
  noun: "Ontology",
  display: {
    label: "List Ontologies",
    description:
      "Lists the ontologies this connection may read, for dropdowns.",
    hidden: true,
  },
  operation: {
    perform,
    sample: {
      id: "ont_01JZ7Q",
      name: "Customer contracts",
      database_name: "contracts",
      workspace_id: "ws_01JZ",
    },
  },
};
