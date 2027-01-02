import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { LoaderCircle, Mail, TriangleAlert } from "lucide-react";
import { ButtonLink, EmptyState, Page, PageHeader, useTitle } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { forgetGoneMail } from "../agent/gmail-draft-api";
import { clearSlackReturn, readSlackReturn } from "../workspace/slack-return";
import {
  GMAIL_FAILURE_COPY,
  clearGmailConnect,
  finishGmail,
  forgetChats,
  gmailConnect,
  gmailFailed,
  gmailFailureCopy,
  gmailQuery,
  googleFailure,
  type GmailBackState,
} from "./gmail-api";
import { tabStorage } from "./sign-ins";

// /gmail/connected (hosted): where Google returns once a person signed in to
// their Gmail for Founder (?code=&state=), or didn't (?error=). What it
// carried was moved into this tab, and the URL made bare, before the app
// made any call (the root layout's SLACK_RETURN_BOOT). Google's return names
// no workspace, so Start kept the one it was for in this tab too
// (gmailConnect). Here it is finished once (a ref keeps <StrictMode>'s second
// effect from spending the state again), then the page goes to Connectors ›
// Gmail in that workspace, or back to the email Founder drafted whose Send
// asked for it, which is told whether Google lets Foundry send. A refusal is said in place,
// in fixed words; Google's own ?error= is told to the WFE, which spends the
// state, and never echoed.

type Phase =
  | { kind: "finishing" }
  | { kind: "failed"; title: string; text: string }
  // This tab holds nothing to finish: opened again, or in another tab.
  | { kind: "lost" };

export function GmailConnectedPage() {
  const navigate = useNavigate(),
    qc = useQueryClient(),
    { notify, user } = useWorkspace();
  const [kept] = useState(() => {
      const ret = readSlackReturn(tabStorage(), [
          "gmail_connected",
          "gmail_error",
        ]),
        connect = gmailConnect(tabStorage());
      return ret && connect
        ? { ret, ws: connect.workspaceId, back: connect.back }
        : null;
    }),
    [phase, setPhase] = useState<Phase>(
      !kept
        ? { kind: "lost" }
        : kept.ret.kind === "gmail_connected"
          ? { kind: "finishing" }
          : {
              kind: "failed",
              ...GMAIL_FAILURE_COPY[googleFailure(kept.ret.error)],
            },
    ),
    started = useRef(false);
  useTitle("Connecting your Gmail");
  useEffect(() => {
    if (started.current) return;
    started.current = true;
    // Spent either way: a reload says there is nothing to finish.
    clearSlackReturn(tabStorage());
    clearGmailConnect(tabStorage());
    if (!kept) return;
    const { ret, ws, back } = kept;
    if (ret.kind === "gmail_error") {
      // Told with its state, which that spends (and reported there); the
      // page says it already.
      if (ret.state)
        void finishGmail(ws, { error: ret.error, state: ret.state }).catch(
          () => undefined,
        );
      else gmailFailed(googleFailure(ret.error));
      return;
    }
    void finishGmail(ws, { code: ret.code, state: ret.state }).then(
      (view) => {
        qc.setQueryData(gmailQuery(ws).queryKey, view);
        // Another Google account's sign-in deleted the chats that read the
        // one before, and the emails drafted in them.
        forgetChats(qc, ws);
        void forgetGoneMail(qc, ws, user.id);
        if (back) {
          const to = new URL(back.path, window.location.origin);
          to.searchParams.set("workspace", ws);
          navigate(to.pathname + to.search, {
            replace: true,
            state: {
              gmailDraft: {
                id: back.draftId,
                sends: view.kind === "kept" && view.sends,
              },
            } satisfies GmailBackState,
          });
          return;
        }
        notify("Founder can read your Gmail now");
        navigate(`${paths.dataGmail()}?workspace=${encodeURIComponent(ws)}`, {
          replace: true,
        });
      },
      (e: unknown) => setPhase({ kind: "failed", ...gmailFailureCopy(e) }),
    );
  }, []);
  const back = (
    <ButtonLink
      size="sm"
      variant="primary"
      to={kept?.back?.path ?? paths.dataGmail()}
    >
      {kept?.back ? "Back to your draft" : "Back to Gmail"}
    </ButtonLink>
  );
  return (
    <Page width="narrow">
      <PageHeader title="Gmail" />
      {phase.kind === "finishing" ? (
        <EmptyState
          icon={LoaderCircle}
          title="Connecting your Gmail…"
          text="This takes a few seconds."
        />
      ) : phase.kind === "failed" ? (
        <div role="alert">
          <EmptyState
            icon={TriangleAlert}
            title={phase.title}
            text={phase.text}
            action={back}
          />
        </div>
      ) : (
        <EmptyState
          icon={Mail}
          title="Nothing to finish here"
          text="This tab didn’t start connecting your Gmail, or it was finished already."
          action={back}
        />
      )}
    </Page>
  );
}
