import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { LoaderCircle, MessageSquare, TriangleAlert } from "lucide-react";
import { sentence } from "../../api";
import { tabStorage } from "../data/sign-ins";
import { ButtonLink, EmptyState, Page, PageHeader, useTitle } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import {
  clearSlackConnect,
  connectFailed,
  finishSlackSearch,
  slackConnectCopy,
  slackConnectWorkspace,
  slackKey,
  slackReturnFailure,
} from "./slack-api";
import { clearSlackReturn, readSlackReturn } from "./slack-return";

// /slack/connected (hosted): where Slack returns once a person signed in to
// Slack for Founder's search (?code=&state=), or cancelled (?error=). What
// it carried was moved into this tab, and the URL made bare, before the app
// made any call (the root layout's SLACK_RETURN_BOOT). Slack's return names
// no workspace, so Start kept the one it was for in this tab too
// (slackConnectWorkspace). Here it is finished once (a ref keeps
// <StrictMode>'s second effect from spending the state again), then the
// page goes back to Founder in Slack in that workspace. A refusal is said
// in place, in the WFE's words: another Slack workspace, a guest, nothing
// granted, a Slack account linked to someone else, an expired state.
// Slack's own ?error= is told to the WFE, which spends the state, and said
// in fixed words (slackConnectCopy), never echoed.

type Phase =
  | { kind: "finishing" }
  | { kind: "failed"; title: string; text: string }
  // This tab holds nothing to finish: opened again, or in another tab.
  | { kind: "lost" };

export function SlackConnectedPage() {
  const navigate = useNavigate(),
    qc = useQueryClient(),
    { notify } = useWorkspace();
  const [kept] = useState(() => {
      const ret = readSlackReturn(tabStorage(), ["connected", "connect_error"]),
        ws = slackConnectWorkspace(tabStorage());
      return ret && ws ? { ret, ws } : null;
    }),
    [phase, setPhase] = useState<Phase>(
      !kept
        ? { kind: "lost" }
        : kept.ret.kind === "connected"
          ? { kind: "finishing" }
          : { kind: "failed", ...slackConnectCopy(kept.ret.error) },
    ),
    started = useRef(false);
  useTitle("Connecting your Slack");
  useEffect(() => {
    if (started.current) return;
    started.current = true;
    // Spent either way: a reload says there is nothing to finish.
    clearSlackReturn(tabStorage());
    clearSlackConnect(tabStorage());
    if (!kept) return;
    const { ret, ws } = kept;
    if (ret.kind === "connect_error") {
      if (!ret.state) {
        connectFailed(
          slackReturnFailure(ret.error) === "cancelled"
            ? "cancelled"
            : "refused",
        );
        return;
      }
      // Spends the state; the page says the cancel in its own words.
      void finishSlackSearch(ws, { error: ret.error, state: ret.state }).catch(
        () => undefined,
      );
      return;
    }
    void finishSlackSearch(ws, { code: ret.code, state: ret.state }).then(
      async () => {
        // A sign-in with no link made one: the whole Slack reads again.
        await qc.invalidateQueries({ queryKey: slackKey(ws) });
        notify("Founder can search your Slack now");
        navigate(
          `${paths.dataCategory("slack")}?workspace=${encodeURIComponent(ws)}`,
          { replace: true },
        );
      },
      (e: Error) =>
        setPhase({
          kind: "failed",
          title: "Your Slack wasn’t connected",
          text: sentence(e.message),
        }),
    );
  }, []);
  const back = (
    <ButtonLink size="sm" variant="primary" to={paths.dataCategory("slack")}>
      Open Founder in Slack
    </ButtonLink>
  );
  return (
    <Page width="narrow">
      <PageHeader title="Slack" />
      {phase.kind === "finishing" ? (
        <EmptyState
          icon={LoaderCircle}
          title="Connecting your Slack…"
          text="Foundry is saving your sign-in. This takes a few seconds."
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
          icon={MessageSquare}
          title="Nothing to finish here"
          text="This tab didn’t start connecting your Slack, or it was finished already. Connect it from Founder in Slack."
          action={back}
        />
      )}
    </Page>
  );
}
