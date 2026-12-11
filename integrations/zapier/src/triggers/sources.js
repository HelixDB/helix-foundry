"use strict";

const { apiUrl } = require("../api");

const perform = async (z) => {
  const response = await z.request({ url: apiUrl("/v1/sources") });
  return response.data.sources.map((s) => ({
    id: s.id,
    name: s.name,
    description: s.description || "",
    text_field: s.text_field || "",
    fields: (s.fields || []).map((f) => f.name).join(", "),
  }));
};

module.exports = {
  key: "sources",
  noun: "API Source",
  display: {
    label: "List API Sources",
    description:
      "Lists the API sources this connection may send data to, for dropdowns.",
    hidden: true,
  },
  operation: {
    perform,
    sample: {
      id: "con_01JZ9A",
      name: "Zapier",
      description: "Deals and tickets from our other tools",
      text_field: "notes",
      fields: "notes, amount",
    },
  },
};
