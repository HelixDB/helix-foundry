"use strict";

const { apiUrl } = require("../api");
const { ontologyField } = require("../fields");

const perform = async (z, bundle) => {
  const ontology = encodeURIComponent(bundle.inputData.ontology_id);
  const response = await z.request({
    url: apiUrl(`/v1/ontologies/${ontology}/documents`),
  });
  return response.data.documents
    .filter((d) => d.status === "uploaded")
    .map((d) => ({
      id: d.id,
      ontology_id: bundle.inputData.ontology_id,
      name: d.name,
      media_type: d.media_type,
      size_bytes: Number(d.size_bytes),
      set_id: d.set_id,
      created_at: d.created_at,
      extraction_status: (d.extraction && d.extraction.status) || "",
      read_kind: (d.read && d.read.kind) || "",
      source_url: (d.source && d.source.url) || "",
    }));
};

module.exports = {
  key: "new_document",
  noun: "Document",
  display: {
    label: "New Document",
    description:
      "Triggers when an ontology gets a new document to read: an upload, or one a connection synced.",
  },
  operation: {
    inputFields: [ontologyField],
    perform,
    sample: {
      id: "doc_01JZ9B",
      ontology_id: "ont_01JZ7Q",
      name: "Globex renewal.pdf",
      media_type: "application/pdf",
      size_bytes: 48213,
      set_id: "set_01JZ7S",
      created_at: "2026-12-01T10:00:00Z",
      extraction_status: "extracted",
      read_kind: "pdf",
      source_url: "",
    },
    outputFields: [
      { key: "id", label: "Document ID" },
      { key: "ontology_id", label: "Ontology ID" },
      { key: "name", label: "Name" },
      { key: "media_type", label: "Media Type" },
      { key: "size_bytes", label: "Size (Bytes)", type: "integer" },
      { key: "set_id", label: "Document Set ID" },
      { key: "created_at", label: "Added At", type: "datetime" },
      { key: "extraction_status", label: "What the Current Load Made of It" },
      { key: "read_kind", label: "Read As" },
      { key: "source_url", label: "Source URL" },
    ],
  },
};
