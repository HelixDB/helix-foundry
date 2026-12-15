"use strict";

const { apiUrl } = require("../api");
const { ontologyField } = require("../fields");

// A load reads and asks can use: all of it written, or part (partial).
const FINISHED = new Set(["ready", "partial"]);

const perform = async (z, bundle) => {
  const ontology = encodeURIComponent(bundle.inputData.ontology_id);
  const response = await z.request({
    url: apiUrl(`/v1/ontologies/${ontology}`),
  });
  return response.data.loads
    .filter((l) => FINISHED.has(l.status))
    .sort((a, b) =>
      String(b.finished_at || b.created_at).localeCompare(
        String(a.finished_at || a.created_at),
      ),
    )
    .map((l) => ({
      id: l.id,
      ontology_id: bundle.inputData.ontology_id,
      version: l.version,
      version_id: l.version_id,
      status: l.status,
      current: l.current,
      created_at: l.created_at,
      finished_at: l.finished_at || "",
      cost_usd: Number(l.usd_micros || 0) / 1e6,
      url: l.url || "",
    }));
};

module.exports = {
  key: "new_ready_load",
  noun: "Load",
  display: {
    label: "New Ready Load",
    description:
      "Triggers when a load of an ontology finishes, so its data is ready to read and ask about.",
  },
  operation: {
    inputFields: [ontologyField],
    perform,
    sample: {
      id: "job_01JZ7R",
      ontology_id: "ont_01JZ7Q",
      version: "foundry-v3",
      version_id: "ver_01JZ7P",
      status: "ready",
      current: true,
      created_at: "2026-12-01T09:00:00Z",
      finished_at: "2026-12-01T09:04:00Z",
      cost_usd: 1.25,
      url: "https://foundry.helix-db.com/ontology/ont_01JZ7Q/loads/job_01JZ7R",
    },
    outputFields: [
      { key: "id", label: "Load ID" },
      { key: "ontology_id", label: "Ontology ID" },
      { key: "version", label: "Version" },
      { key: "version_id", label: "Version ID" },
      { key: "status", label: "Status" },
      { key: "current", label: "Current", type: "boolean" },
      { key: "created_at", label: "Started At", type: "datetime" },
      { key: "finished_at", label: "Finished At", type: "datetime" },
      { key: "cost_usd", label: "Cost (USD)", type: "number" },
      { key: "url", label: "URL" },
    ],
  },
};
