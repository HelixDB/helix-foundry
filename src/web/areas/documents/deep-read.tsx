import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ScanText, TriangleAlert } from "lucide-react";
import type { FoundryDocument } from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { errorText, refusalOf } from "../../api";
import { Button } from "../../kit";
import { canManage, useWorkspace } from "../../ui";
import { Callout } from "../ontology/parts";
import { SettingsLinked } from "../workspace/ai-gate";
import { AllowanceRefusal, isAllowanceUsed } from "../workspace/allowance";
import {
  documentQueries,
  documentsChanged,
  startDeepRead,
} from "./documents-api";
import { deepReadOffer, fileRead } from "./model";

// A scanned PDF on its Data page: a PDF whose standard read found no text,
// or whose deep read failed. Ontologies can't read it until its text is
// read, so the callout says so and, from its quote, offers an owner or
// admin to have the workspace's model read it a page at a time (a deep
// read), with its pages (and its cost, on an install); or says why not where something can be
// done about it. Once asked, the document reads as being read with AI and
// PdfReadCallout takes over: loads wait for it, then read its text.

/** True for a document DeepReadCallout is shown for in place of PdfReadCallout. */
export function isScan(d: FoundryDocument) {
  const r = fileRead(d);
  return r.state === "failed" && !!r.scanned;
}

export function DeepReadCallout({
  document: d,
}: {
  document: FoundryDocument;
}) {
  const { id: ws, role } = useWorkspace(),
    qc = useQueryClient(),
    read = fileRead(d),
    quote = useQuery(documentQueries.deepRead(ws, d.id)),
    offer = deepReadOffer(quote.data, canManage(role)),
    [refusal, setRefusal] = useState<unknown>(null);
  const start = useMutation({
    mutationFn: () => startDeepRead(ws, d.id),
    onSuccess: async () => {
      setRefusal(null);
      trackEvent("document_deep_read_started");
      await documentsChanged(qc, ws);
    },
    onError: (e) => {
      trackEvent("document_deep_read_refused", { reason: refusalOf(e) });
      setRefusal(e);
      void qc.invalidateQueries({
        queryKey: [ws, "documents", d.id, "deep-read"],
      });
    },
  });
  if (read.state !== "failed") return null;
  const why = read.deep
    ? read.message
    : "It’s a scan: its pages are pictures, with no text for ontologies to read.";
  return (
    <Callout
      icon={TriangleAlert}
      tone="danger"
      title={
        read.deep ? "Reading it with AI failed" : "Ontologies can’t read it"
      }
      text={why}
      action={
        offer.kind === "offer" && (
          <Button
            size="sm"
            variant="primary"
            icon={ScanText}
            pending={start.isPending}
            onClick={() => start.mutate()}
          >
            {offer.again ? "Read with AI again" : "Read with AI"}
          </Button>
        )
      }
    >
      {offer.kind === "offer" && <p className="dc-deep-note">{offer.text}</p>}
      {offer.kind === "refused" && (
        <p className="dc-deep-note">
          {offer.settings ? <SettingsLinked text={offer.text} /> : offer.text}
        </p>
      )}
      {isAllowanceUsed(refusal) ? (
        <AllowanceRefusal error={refusal} />
      ) : (
        !!refusal && <p role="alert">{errorText(refusal)}</p>
      )}
    </Callout>
  );
}
