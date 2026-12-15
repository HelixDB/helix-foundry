"use strict";

const { createHash } = require("crypto");
const { apiUrl } = require("../api");

// A piece's id: 1 to 128 printable ASCII characters without spaces.
const PIECE_ID = /^[\x21-\x7e]{1,128}$/;
// Fields every piece has already, which its data may not name.
const RESERVED = ["id", "received_at", "occurred_at"];

/** The piece's data: the JSON object, then the key-value fields over it. */
const dataOf = (z, inputData) => {
  let data = {};
  if (inputData.data_json) {
    try {
      data = JSON.parse(inputData.data_json);
    } catch {
      data = undefined;
    }
    if (!data || typeof data !== "object" || Array.isArray(data)) {
      throw new z.errors.Error(
        'Data (JSON) must be one JSON object, such as {"amount": 120}.',
        "invalid_data",
        400,
      );
    }
  }
  Object.assign(data, inputData.data || {});
  const reserved = RESERVED.filter((key) => Object.hasOwn(data, key));
  if (reserved.length > 0) {
    throw new z.errors.Error(
      `The data may not have a top-level ${reserved.join(", ")}: every piece has those already. Rename the field.`,
      "invalid_data",
      400,
    );
  }
  if (Object.keys(data).length === 0) {
    throw new z.errors.Error(
      "Give the piece some data: at least one field.",
      "invalid_data",
      400,
    );
  }
  return data;
};

const perform = async (z, bundle) => {
  const {
    source_id: source,
    piece_id: id,
    occurred_at: occurredAt,
  } = bundle.inputData;
  if (!PIECE_ID.test(id || "")) {
    throw new z.errors.Error(
      "The Piece ID must be 1 to 128 characters of printable ASCII with no spaces.",
      "invalid_data",
      400,
    );
  }
  const piece = {
    id,
    ...(occurredAt ? { occurred_at: occurredAt } : {}),
    data: dataOf(z, bundle.inputData),
  };
  const response = await z.request({
    url: apiUrl(`/v1/sources/${encodeURIComponent(source)}/pieces`),
    method: "POST",
    // The key is the piece itself: Zapier's replay of a step whose answer was
    // lost sends the same key, which the API answers with the first send. A
    // later run sending the same piece again changes nothing either way.
    headers: {
      "Idempotency-Key": createHash("sha256")
        .update(`${source}\u0000${JSON.stringify(piece)}`)
        .digest("hex"),
      "Content-Type": "application/json",
    },
    body: { pieces: [piece] },
  });
  const sent = response.data;
  return {
    id: `${sent.event_source_id}:${sent.seq}`,
    piece_id: id,
    event_source_id: sent.event_source_id,
    seq: sent.seq,
    received_at: sent.received_at,
    replayed: sent.replayed,
    new_fields: (sent.new_fields || []).map((f) => f.name).join(", "),
    percent_full: (sent.capacity && sent.capacity.percent_full) || 0,
    warning: sent.warning || "",
  };
};

module.exports = {
  key: "send_data",
  noun: "Piece",
  display: {
    label: "Send Data to an API Source",
    description:
      "Sends one piece of data to a Foundry API source, which the ontologies reading it take into their graph. A piece with the same ID replaces it.",
  },
  operation: {
    inputFields: [
      {
        key: "source_id",
        label: "API Source",
        required: true,
        dynamic: "sources.id.name",
        helpText:
          "An API source this connection was approved for. Make one in Foundry under Connectors › New connector › API source.",
      },
      {
        key: "piece_id",
        label: "Piece ID",
        required: true,
        helpText:
          "Unique in the source, such as the record's ID in the app it comes from: sending the same ID again replaces the piece. 1 to 128 printable characters, no spaces.",
      },
      {
        key: "occurred_at",
        label: "Occurred At",
        type: "datetime",
        helpText: "Optional. When it happened.",
      },
      {
        key: "data",
        label: "Data",
        dict: true,
        helpText:
          "The piece's fields, each a key and a value. Values are sent as text; use Data (JSON) for numbers, true/false or nested values.",
      },
      {
        key: "data_json",
        label: "Data (JSON)",
        type: "text",
        helpText:
          "Optional. The piece's fields as one JSON object. Data's fields are added over it. A field keeps the JSON type it was first sent with.",
      },
    ],
    perform,
    sample: {
      id: "con_01JZ9A:42",
      piece_id: "deal-1042",
      event_source_id: "con_01JZ9A",
      seq: "42",
      received_at: "2026-12-01T10:00:00Z",
      replayed: false,
      new_fields: "amount",
      percent_full: 3,
      warning: "",
    },
    outputFields: [
      { key: "piece_id", label: "Piece ID" },
      { key: "event_source_id", label: "API Source ID" },
      { key: "seq", label: "Send Number" },
      { key: "received_at", label: "Received At", type: "datetime" },
      { key: "replayed", label: "Already Sent", type: "boolean" },
      { key: "new_fields", label: "New Fields" },
      { key: "percent_full", label: "Source Percent Full", type: "integer" },
      { key: "warning", label: "Warning" },
    ],
  },
};
