import { useEffect, useId, useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Check, CreditCard, Gem, LoaderCircle, Sparkles } from "lucide-react";
import type { FoundryPlan } from "../../../shared/wfe";
import {
  Button,
  ConfirmDialog,
  Dialog,
  Panel,
  SkeletonText,
  Tag,
  cx,
  plural,
} from "../../kit";
import { trackBeforeLeaving } from "../../analytics";
import { paths } from "../../paths";
import {
  LoadFailed,
  canManage,
  useWorkspace,
  type ShellWorkspace,
} from "../../ui";
import {
  PAID_TIERS,
  PLAN_FEATURES,
  PLAN_PRICE,
  PLAN_USAGE,
  TIER_NAME,
  billingPortalUrl,
  cancelPlan,
  checkoutFailure,
  daysLeft,
  endedNotice,
  endingText,
  forgetCheckout,
  pendingCheckout,
  planDay,
  planKey,
  planQuery,
  planSummary,
  rememberCheckout,
  resumePlan,
  startCheckout,
  type PaidSummary,
  type PaidTier,
  type PlanSummary,
  type Tier,
} from "./plan";
import { useAllowance } from "./allowance";
import { aiUsage, usageKey } from "./usage";
import { errorText } from "../../api";

// Settings › Plan: where the workspace stands with its Foundry plan (a trial
// of Pro, Pro or Max, ended, or Free), buying Pro or Max (on Stripe Checkout,
// or at once with a card on file), switching between them, cancelling and
// resuming at the period end, and the hosted billing portal. Checkout returns here (the WFE's return URL is
// /settings/billing), and the page keeps reading the plan until the plan it
// bought shows.

// How long the page keeps reading the plan after a checkout.
const CONFIRM_MS = 60_000;

const MAX_NOTE = "Max adds more soon.";
const tierIcon = { pro: Sparkles, max: Gem };

// After a checkout of `tier`: "checking" reads the plan every 2 s until it
// shows; "slow" when it has not after CONFIRM_MS (Back on the Stripe page, or
// a slow payment), with a way to check again.
type Confirm = { step: "idle" } | { step: "checking" | "slow"; tier: PaidTier };

// What a checkout left the page to do: read the plan, which a card on file
// was charged for (a plan) or may have been (an error message).
type Outcome = { tier: PaidTier } & (
  | { plan: FoundryPlan }
  | { unsure: string }
);

/**
 * One purchase of `tier`, or a switch to it, with a new client token (callers
 * disable their button meanwhile). Null when the browser is leaving for
 * Stripe Checkout; throws when the BFF or the WFE refused, so nothing was
 * charged.
 */
async function purchase(
  workspaceId: string,
  tier: PaidTier,
  promoCode?: string,
): Promise<Outcome | null> {
  try {
    const result = await startCheckout({
      workspaceId,
      clientToken: crypto.randomUUID(),
      promoCode,
      tier,
    });
    rememberCheckout(workspaceId, tier);
    if (result.kind === "redirect") {
      window.location.assign(result.url);
      return null;
    }
    return { tier, plan: result.plan };
  } catch (err) {
    if (checkoutFailure(err) === "refused") throw err;
    rememberCheckout(workspaceId, tier);
    return { tier, unsure: errorText(err) };
  }
}

/**
 * The plan's name, how it stands in a word, and in a sentence. A trial whose
 * AI is used up (`usedUp`) still syncs, and answers nothing until it is paid
 * for.
 */
function standing(
  s: PlanSummary,
  ws: Pick<ShellWorkspace, "role" | "name">,
  usedUp: boolean,
): { title: string; tag?: ReactNode; text: string } {
  switch (s.state) {
    case "free":
      return {
        title: "Foundry Free",
        tag: <Tag>Free</Tag>,
        text: "Connect any source, sync it daily and generate an ontology. Upgrade for faster syncs.",
      };
    case "scheduled":
      return {
        title: "Foundry Free",
        tag: <Tag>Free</Tag>,
        text: `Your free trial of Pro starts on ${planDay(s.startsAt)} and ends on ${planDay(s.endsAt)}. After that it needs a card to keep syncing and answering.`,
      };
    case "trial":
      return {
        title: `Foundry Pro, ${plural(daysLeft(s.endsAt), "day")} left`,
        tag: <Tag tone="accent">Trial</Tag>,
        text: usedUp
          ? `Your trial ends on ${planDay(s.endsAt)}, and its AI is used up. Syncing goes on, but questions, Founder, loads, drafts and agents have stopped${canManage(ws.role) ? " until you add a card" : ""}.`
          : `Your trial ends on ${planDay(s.endsAt)}.${canManage(ws.role) ? " Add a card to keep syncing and answering." : ""}`,
      };
    case "ended":
      return endedNotice(s.why, ws);
    default: {
      const end = planDay(s.periodEnd),
        name = TIER_NAME[s.tier];
      return {
        title: `Foundry ${name}`,
        ...(s.state === "renewing"
          ? {
              tag: <Tag tone="success">Active</Tag>,
              text: end ? `Renews on ${end}.` : "Renews every month.",
            }
          : s.state === "ending"
            ? {
                tag: <Tag tone="warning">Ending</Tag>,
                text: endingText(s),
              }
            : {
                tag: <Tag tone="danger">Payment due</Tag>,
                text: `The last invoice wasn’t paid. ${canManage(ws.role) ? "Update the payment method" : `Ask an owner or admin of ${ws.name} to update the payment method`}, or ${s.next === null ? "Foundry stops working on new data" : `${ws.name} loses ${name}`}.`,
              }),
      };
    }
  }
}

/** What a workspace that pays for nothing yet buys a plan from. */
type Buying = Exclude<PlanSummary, PaidSummary>;

/**
 * `tier` as its card and the checkout list it, beside the plan held.
 * `usageCounts` is whether how much AI a plan includes decides what runs.
 */
function features(
  tier: Tier,
  s: PlanSummary,
  usageCounts: boolean,
): readonly string[] {
  if (tier === "free" || s.state === "free" || s.state === "scheduled")
    return PLAN_FEATURES[tier];
  // No Free beside it: how much the plan holds beside the other, or, where
  // that is the same on each, what every plan has.
  return [
    usageCounts || s.state === "trial" || s.state === "ended"
      ? PLAN_USAGE[tier]
      : PLAN_FEATURES.free[0]!,
    ...PLAN_FEATURES[tier].slice(1),
  ];
}

// Paying for the first time, or again: pick Pro or Max (helix-foundry's
// ChoiceCard radios), add a promotion code, and pay on Stripe Checkout, or at
// once with a card on file.
function UpgradeDialog({
  from,
  initial,
  onClose,
  onDone,
}: {
  from: Buying;
  initial: PaidTier;
  onClose: () => void;
  onDone: (outcome: Outcome) => void;
}) {
  const { id, name } = useWorkspace();
  const ids = useId();
  const [tier, setTier] = useState(initial),
    [promo, setPromo] = useState(""),
    [error, setError] = useState(""),
    [pending, setPending] = useState(false);
  return (
    <Dialog
      title={
        from.state === "trial" || from.state === "ended"
          ? "Add a card"
          : "Upgrade Foundry"
      }
      description={
        from.state === "trial"
          ? `Choose a plan for ${name}. You’re charged today, and your trial ends.`
          : from.state === "ended"
            ? `Choose a plan for ${name}. You’re charged today, and Foundry starts working again.`
            : `Choose a plan for ${name}. A saved payment method may be charged immediately. Otherwise, you’ll complete payment on Stripe.`
      }
      onClose={onClose}
    >
      <form
        data-replay-block
        onSubmit={async (e) => {
          e.preventDefault();
          setPending(true);
          setError("");
          try {
            await trackBeforeLeaving("upgrade_clicked", {
              tier,
              from: from.state,
            });
            const outcome = await purchase(id, tier, promo);
            // Stays pending while the browser leaves for Stripe.
            if (outcome) onDone(outcome);
          } catch (err) {
            setError(errorText(err));
            setPending(false);
          }
        }}
      >
        <fieldset className="plain-fieldset">
          <legend className="hf-sr-only">Plan</legend>
          <div className="choice-options wk-tier-options">
            {PAID_TIERS.map((t) => {
              const Icon = tierIcon[t];
              return (
                <label
                  key={t}
                  className={cx("choice-card", tier === t && "selected")}
                >
                  <span className="choice-card-icon" aria-hidden="true">
                    <Icon strokeWidth={1.5} />
                  </span>
                  <span className="choice-card-heading">
                    <input
                      type="radio"
                      name="tier"
                      value={t}
                      checked={tier === t}
                      disabled={pending}
                      onChange={() => setTier(t)}
                      aria-label={TIER_NAME[t]}
                      aria-describedby={`${ids}-${t}`}
                    />
                    <strong>{TIER_NAME[t]}</strong>
                  </span>
                  <span id={`${ids}-${t}`} className="choice-card-description">
                    {PLAN_PRICE[t]} a month
                  </span>
                </label>
              );
            })}
          </div>
        </fieldset>
        <ul className="wk-plan-features">
          {(from.state === "trial" || from.state === "ended"
            ? features(tier, from, false)
            : PLAN_FEATURES[tier].slice(1)
          ).map((f) => (
            <li key={f}>
              <Check size={14} aria-hidden />
              {f}
            </li>
          ))}
        </ul>
        {tier === "max" && <p className="wk-note wk-tier-note">{MAX_NOTE}</p>}
        <label className="hf-field">
          <span>Promotion code</span>
          <input
            autoComplete="off"
            placeholder="Optional"
            value={promo}
            onChange={(e) => setPromo(e.target.value)}
          />
        </label>
        {error && (
          <p role="alert" className="hf-form-error">
            {error}
          </p>
        )}
        <div className="hf-form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" pending={pending}>
            {from.state === "trial" || from.state === "ended"
              ? "Continue with"
              : "Upgrade to"}{" "}
            {TIER_NAME[tier]}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

// From one paid plan to the other: the WFE attaches the other plan, which
// replaces the held one (one Autumn group), at once going up and with the
// paid period's end going down.
function SwitchDialog({
  held: { tier: from, periodEnd },
  to,
  onClose,
  onDone,
}: {
  held: PaidSummary;
  to: PaidTier;
  onClose: () => void;
  onDone: (outcome: Outcome) => void;
}) {
  const { id, name } = useWorkspace();
  const [error, setError] = useState(""),
    [pending, setPending] = useState(false);
  return (
    <ConfirmDialog
      title={`Switch to Foundry ${TIER_NAME[to]}?`}
      description={`${name} moves from ${TIER_NAME[from]} at ${PLAN_PRICE[from]} a month to ${TIER_NAME[to]} at ${PLAN_PRICE[to]} a month, ${to === "max" ? "starting now" : `on ${planDay(periodEnd) || "the day this period ends"}`}. Every connection stays on.`}
      confirmLabel={`Switch to ${TIER_NAME[to]}`}
      cancelLabel={`Keep ${TIER_NAME[from]}`}
      pending={pending}
      onConfirm={async () => {
        setPending(true);
        setError("");
        try {
          await trackBeforeLeaving("upgrade_clicked", { tier: to, from });
          const outcome = await purchase(id, to);
          if (outcome) onDone(outcome);
        } catch (err) {
          setError(errorText(err));
          setPending(false);
        }
      }}
      onCancel={onClose}
    >
      {error && (
        <p role="alert" className="hf-form-error">
          {error}
        </p>
      )}
    </ConfirmDialog>
  );
}

function PlanCard({
  tier,
  features,
  current,
  action,
}: {
  tier: Tier;
  features: readonly string[];
  current: boolean;
  action: ReactNode;
}) {
  return (
    <section
      className={cx("wk-plan-card", current && "is-current")}
      aria-label={`Foundry ${TIER_NAME[tier]}`}
    >
      <header>
        <h3>{TIER_NAME[tier]}</h3>
        {current && <Tag tone="accent">Current plan</Tag>}
      </header>
      <p className="wk-plan-price">
        <strong className="hf-num">{PLAN_PRICE[tier]}</strong>
        <span>per month</span>
      </p>
      <ul className="wk-plan-features">
        {features.map((f) => (
          <li key={f}>
            <Check size={14} aria-hidden />
            {f}
          </li>
        ))}
      </ul>
      {tier === "max" && <p className="wk-note">{MAX_NOTE}</p>}
      {action && <div className="wk-plan-card-action">{action}</div>}
    </section>
  );
}

export function BillingTab() {
  const ws = useWorkspace(),
    { id, name, role, notify } = ws;
  const qc = useQueryClient(),
    manager = canManage(role);
  const [confirm, setConfirm] = useState<Confirm>(() => {
      const tier = pendingCheckout(id);
      return tier ? { step: "checking", tier } : { step: "idle" };
    }),
    [upgrading, setUpgrading] = useState<PaidTier | null>(null),
    [switching, setSwitching] = useState<PaidTier | null>(null),
    [cancelling, setCancelling] = useState(false),
    [busy, setBusy] = useState<"cancel" | "resume" | "portal" | null>(null);
  const checking = confirm.step === "checking";
  const plan = useQuery({
    ...planQuery(id),
    ...(checking && { staleTime: 0, refetchInterval: 2000 }),
  });
  const { ai, words: usedUp } = useAllowance();
  const s = planSummary(plan.data),
    known = !plan.isPending && !plan.error,
    // The plan it pays for; none while it is tried, ended or Free.
    paid = "tier" in s ? s : null,
    held = paid ? TIER_NAME[paid.tier] : "",
    now = standing(s, ws, !!usedUp);

  // Runs per state change, not per render, so the timer runs once.
  useEffect(() => {
    if (confirm.step === "idle") return;
    if (paid?.tier === confirm.tier || paid?.next === confirm.tier) {
      forgetCheckout();
      setConfirm({ step: "idle" });
      // The plan bought includes AI of its own.
      void qc.invalidateQueries({ queryKey: usageKey(id) });
      notify(
        paid.tier === confirm.tier
          ? `${name} is on Foundry ${TIER_NAME[confirm.tier]}`
          : `${name} switches to Foundry ${TIER_NAME[confirm.tier]} on ${planDay(paid.periodEnd) || "the day this period ends"}`,
      );
      return;
    }
    if (confirm.step !== "checking") return;
    const timer = setTimeout(() => {
      forgetCheckout();
      setConfirm({ step: "slow", tier: confirm.tier });
    }, CONFIRM_MS);
    return () => clearTimeout(timer);
  }, [confirm, paid?.tier, paid?.next]);

  // Back from Stripe can restore this page from the back-forward cache, with
  // a checkout dialog still waiting: close it and read the plan.
  useEffect(() => {
    const restored = (e: PageTransitionEvent) => {
      if (!e.persisted) return;
      setUpgrading(null);
      setSwitching(null);
      const tier = pendingCheckout(id);
      if (tier) setConfirm({ step: "checking", tier });
    };
    window.addEventListener("pageshow", restored);
    return () => window.removeEventListener("pageshow", restored);
  }, [id]);

  const checkedOut = (outcome: Outcome) => {
    setUpgrading(null);
    setSwitching(null);
    if ("plan" in outcome) qc.setQueryData(planKey(id), outcome.plan);
    else notify(outcome.unsure, true);
    setConfirm({ step: "checking", tier: outcome.tier });
  };
  const change = async (
    which: "cancel" | "resume",
    message: (plan: FoundryPlan) => string,
  ) => {
    setBusy(which);
    try {
      const next = await (which === "cancel" ? cancelPlan : resumePlan)(id);
      qc.setQueryData(planKey(id), next);
      notify(message(next));
      setCancelling(false);
    } catch (e) {
      notify(errorText(e), e);
    } finally {
      setBusy(null);
    }
  };
  const openPortal = async () => {
    setBusy("portal");
    try {
      const url = await billingPortalUrl(id);
      await trackBeforeLeaving("billing_portal_opened");
      window.location.assign(url);
    } catch (e) {
      notify(errorText(e), e);
      setBusy(null);
    }
  };

  const action =
    !manager || !known ? null : !paid ? (
      <Button
        variant="primary"
        icon={
          s.state === "trial" || s.state === "ended" ? CreditCard : Sparkles
        }
        disabled={checking}
        onClick={() => setUpgrading("pro")}
      >
        {s.state === "trial" || s.state === "ended" ? "Add a card" : "Upgrade"}
      </Button>
    ) : paid.state === "ending" ? (
      <Button
        variant="primary"
        pending={busy === "resume"}
        onClick={() =>
          void change("resume", () => `${name} will stay on Foundry ${held}`)
        }
      >
        Resume {held}
      </Button>
    ) : paid.state === "pastDue" ? (
      <Button
        variant="primary"
        icon={CreditCard}
        pending={busy === "portal"}
        onClick={() => void openPortal()}
      >
        Update payment method
      </Button>
    ) : (
      <Button variant="ghost" onClick={() => setCancelling(true)}>
        Cancel {held}
      </Button>
    );

  // Each paid plan's card offers itself: bought while nothing is paid,
  // switched to from the other paid plan (not while an invoice is unpaid).
  const offer = (tier: Tier) =>
    !manager ||
    !known ||
    tier === "free" ||
    tier === paid?.tier ||
    tier === paid?.next ||
    paid?.state === "pastDue" ? null : (
      <Button
        size="sm"
        disabled={checking}
        onClick={() => (paid ? setSwitching(tier) : setUpgrading(tier))}
      >
        {paid ? "Switch to" : "Choose"} {TIER_NAME[tier]}
      </Button>
    );

  return (
    <>
      <Panel
        title="Plan"
        subtitle="Billed per workspace."
        actions={
          manager && (
            <Button
              size="sm"
              icon={CreditCard}
              pending={busy === "portal"}
              onClick={() => void openPortal()}
            >
              Manage billing
            </Button>
          )
        }
      >
        {plan.isPending ? (
          <SkeletonText lines={2} />
        ) : plan.error ? (
          <div className="wk-plan-error">
            <LoadFailed
              what="the plan"
              error={plan.error}
              retry={plan.refetch}
            />
          </div>
        ) : (
          <div className="wk-plan-current">
            <div>
              <h2 className="wk-plan-name">
                {now.title} {now.tag}
              </h2>
              <p>{now.text}</p>
              {ai && (
                <p>
                  {ai.ownKey
                    ? "Runs on your own model key."
                    : `${aiUsage(ai).used} of its AI used.`}{" "}
                  <Link to={paths.settings("usage")}>See usage</Link>
                </p>
              )}
              {checking && (
                <p role="status" className="wk-plan-confirming">
                  <LoaderCircle size={14} className="hf-spin" aria-hidden />
                  Checking your payment…
                </p>
              )}
              {confirm.step === "slow" && paid?.tier !== confirm.tier && (
                <p role="status" className="wk-plan-confirming">
                  {TIER_NAME[confirm.tier]} hasn’t shown up yet. If you finished
                  paying, it can take a few minutes.
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() =>
                      setConfirm({ step: "checking", tier: confirm.tier })
                    }
                  >
                    Check again
                  </Button>
                </p>
              )}
            </div>
            {action}
          </div>
        )}
      </Panel>
      {known && (
        <div className="wk-plans">
          {/* Free only beside a workspace that is on it. */}
          {(s.state === "free" || s.state === "scheduled"
            ? (["free", ...PAID_TIERS] as const)
            : PAID_TIERS
          ).map((t) => (
            <PlanCard
              key={t}
              tier={t}
              features={features(t, s, !!ai)}
              current={
                paid
                  ? paid.tier === t
                  : t === "free" /* shown only while it is held */
              }
              action={offer(t)}
            />
          ))}
        </div>
      )}
      {!manager && (
        <p className="wk-note">Only owners and admins can change the plan.</p>
      )}
      {upgrading && !("tier" in s) && (
        <UpgradeDialog
          from={s}
          initial={upgrading}
          onClose={() => setUpgrading(null)}
          onDone={checkedOut}
        />
      )}
      {switching && paid && (
        <SwitchDialog
          held={paid}
          to={switching}
          onClose={() => setSwitching(null)}
          onDone={checkedOut}
        />
      )}
      {cancelling && paid && (
        <ConfirmDialog
          title={`Cancel Foundry ${held}?`}
          description={endingText(paid)}
          confirmLabel={`Cancel ${held}`}
          cancelLabel={`Keep ${held}`}
          tone="danger"
          pending={busy === "cancel"}
          onConfirm={() =>
            change("cancel", (next) => {
              const end = planSummary(next);
              return "tier" in end && end.periodEnd
                ? `Foundry ${TIER_NAME[end.tier]} ends on ${planDay(end.periodEnd)}`
                : `Foundry ${held} will end at the end of this period`;
            })
          }
          onCancel={() => setCancelling(false)}
        />
      )}
    </>
  );
}
