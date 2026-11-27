// The planted golden set (plan §14), written by `sample-company.mjs --plant`
// into local/acme/eval: Acme Corp's tables as the shipped acme.sql has them,
// plus plants a detector must find (P1 to P14 and P16), as two full database
// snapshots, the anchor day's and a week later (anchor+7d.sql), each loadable
// into an empty PostgreSQL; the eval-only CSV table file crm_accounts.csv and
// table contacts_extra; the eval versions (acme.json's ontology and mappings
// with what the plants need); and planted.json, each plant's numbers measured
// from the finished tables, which the detector tests compare against.
//
// It reads the shipped rows and writes nothing of them: every random choice
// comes from its own seeded generator, so the shipped files stay as they are.
// Every name is invented; emails use .example domains.

import { readFileSync } from "node:fs";
import { join } from "node:path";

// ---------------------------------------------------------------- Helpers

let seed = 20261028;
function rand() {
  seed = (seed + 0x6d2b79f5) | 0;
  let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
  t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
  return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
}
const int = (lo, hi) => lo + Math.floor(rand() * (hi - lo + 1));
const pick = (xs) => xs[Math.floor(rand() * xs.length)];
function weighted(weights) {
  const entries = Object.entries(weights),
    total = entries.reduce((n, [, w]) => n + w, 0);
  let r = rand() * total;
  for (const [key, w] of entries) if ((r -= w) < 0) return key;
  return entries.at(-1)[0];
}
function shuffled(xs) {
  const out = [...xs];
  for (let i = out.length - 1; i > 0; i--) {
    const j = Math.floor(rand() * (i + 1));
    [out[i], out[j]] = [out[j], out[i]];
  }
  return out;
}

const date = (s) => new Date(s.slice(0, 10) + "T00:00:00Z");
const iso = (d) => d.toISOString().slice(0, 10);
const addDays = (s, n) => iso(new Date(date(s).getTime() + n * 86_400_000));
function addMonths(s, n) {
  const d = date(s);
  d.setUTCMonth(d.getUTCMonth() + n);
  return iso(d);
}
const monthsBetween = (a, b) =>
  (date(b).getUTCFullYear() - date(a).getUTCFullYear()) * 12 +
  date(b).getUTCMonth() -
  date(a).getUTCMonth();
const daysBetween = (a, b) => (date(b) - date(a)) / 86_400_000;
const money = (n) => (Math.round(n * 100) / 100).toFixed(2);
const monthsFrom = (from, to) =>
  Array.from({ length: monthsBetween(from, to) + 1 }, (_, i) =>
    addMonths(from, i),
  );
const stamp = (day, minutes) =>
  new Date(date(day).getTime() + minutes * 60_000).toISOString().slice(0, 16) +
  ":00Z";
const shift = (at, hours) =>
  new Date(new Date(at).getTime() + hours * 3_600_000)
    .toISOString()
    .slice(0, 16) + ":00Z";

/** A deep copy of plain data. */
const clone = (x) => JSON.parse(JSON.stringify(x));
const sum = (xs) => xs.reduce((a, b) => a + b, 0);
const mean = (xs) => sum(xs) / xs.length;
const varSamp = (xs) => {
  const m = mean(xs);
  return sum(xs.map((x) => (x - m) ** 2)) / (xs.length - 1);
};
const median = (xs) => {
  const s = [...xs].sort((a, b) => a - b),
    h = s.length >> 1;
  return s.length % 2 ? s[h] : (s[h - 1] + s[h]) / 2;
};
const round = (x, d = 4) => Math.round(x * 10 ** d) / 10 ** d;
/** Welch's z of one sample against another. */
const welch = (a, b) =>
  (mean(a) - mean(b)) /
  Math.sqrt(varSamp(a) / a.length + varSamp(b) / b.length);

// ---------------------------------------------------------------- The plants

/** The calendar's own season: summer high, winter low. */
const season = (month, amplitude) =>
  1 + amplitude * Math.cos(((Number(month.slice(5, 7)) - 6) * Math.PI) / 6);

/** Accounts only the eval's CRM table file states (P11); they have no segment. */
const CRM_ONLY = 30;
/** Prospects that grow into Enterprise: 15 pp of the accounts a load holds. */
const PROSPECTS = 23;

export function plant({ rows, schema, today, vocab, dump }) {
  const t = clone(rows);
  const TODAY = today;
  const { FIRST, LAST, TITLES, CITIES, SUBJECTS, STAFF, HOURS } = vocab;
  const managers = Object.values(STAFF);
  // The last 30-day windows before the anchor: window k is [W[k][0], W[k][1]).
  const W = [0, 1, 2, 3].map((k) => [
    addDays(TODAY, -30 * (k + 1)),
    addDays(TODAY, -30 * k),
  ]);
  const inWin = (day, k) => day.slice(0, 10) >= W[k][0] && day < W[k][1];

  const slug = (s) =>
    s
      .toLowerCase()
      .replace(/&/g, "and")
      .replace(/[^a-z0-9]+/g, " ")
      .trim();
  const accountById = () =>
    Object.fromEntries(t.accounts.map((a) => [a.account_id, a]));
  for (const s of t.subscriptions)
    s.segment = accountById()[s.account_id].segment;

  // ------------------------------------------------ Accounts and contacts

  const ADJ = [
    "Amber",
    "Birch",
    "Cedar",
    "Dune",
    "Ember",
    "Flint",
    "Gale",
    "Harbor",
    "Iris",
    "Jasper",
    "Kestrel",
    "Lumen",
    "Maple",
    "Nimbus",
    "Onyx",
    "Pike",
    "Quill",
    "Russet",
    "Slate",
    "Tarn",
    "Umber",
    "Vesper",
    "Willow",
    "Yonder",
    "Zephyr",
  ];
  const TRADES = [
    ["Mechanical", "Mechanical contracting"],
    ["Electrical", "Electrical contracting"],
    ["Heating", "Heating"],
    ["Plumbing", "Plumbing"],
    ["Cleaning", "Commercial cleaning"],
    ["Lifts", "Elevator maintenance"],
    ["Glazing", "Glazing"],
    ["Roofing", "Roofing"],
    ["Paving", "Paving"],
    ["Pest Control", "Pest control"],
    ["Fire Safety", "Fire safety"],
    ["Security", "Security systems"],
    ["Pumps", "Water utilities"],
    ["Fabrication", "Metal fabrication"],
    ["Refrigeration", "Refrigeration"],
    ["Drainage", "Drainage"],
    ["Telecom", "Telecoms installation"],
  ];
  const SUFFIX = ["Ltd", "Inc.", "Group", "Services", "Co.", "Partners"];
  const taken = new Set(t.accounts.map((a) => a.name));
  const domains = new Set(
    t.contacts.map((c) => c.email.slice(c.email.indexOf("@") + 1)),
  );
  const makeCompany = () => {
    for (;;) {
      const [trade, industry] = pick(TRADES),
        name = `${pick(ADJ)} ${trade} ${pick(SUFFIX)}`;
      const domain = slug(name).split(" ").slice(0, 2).join("") + ".example";
      if (taken.has(name) || domains.has(domain)) continue;
      taken.add(name);
      domains.add(domain);
      return { name, industry, domain };
    }
  };

  // 80 more accounts, with no documents about them: 13 Enterprise, 30 SMB,
  // 37 Mid-market. The last 23 Mid-market are prospects, which have no
  // subscription, so a week later they can grow into Enterprise (P3): 23 of
  // the 150 accounts the eval versions load (the 30 of P11 included) is 15 pp.
  const quota = shuffled([
    ...Array(13).fill("Enterprise"),
    ...Array(30).fill("SMB"),
    ...Array(37).fill("Mid-market"),
  ]);
  const fresh = quota.map((segment, i) => {
    const { name, industry, domain } = makeCompany();
    const country = weighted({
      "United States": 50,
      "United Kingdom": 20,
      Canada: 15,
      Australia: 10,
      Ireland: 5,
    });
    const employees =
      segment === "Enterprise"
        ? int(200, 600) * 5
        : segment === "Mid-market"
          ? int(40, 199) * 5
          : int(5, 39) * 5;
    return {
      account_id: "",
      name,
      industry,
      country,
      city: pick(CITIES[country]),
      employees,
      segment,
      account_manager: managers[i % managers.length].email,
      customer_since: "",
      domain,
      prospect: false,
    };
  });
  const midmarket = fresh.filter((a) => a.segment === "Mid-market");
  midmarket.slice(-PROSPECTS).forEach((a) => (a.prospect = true));
  // Customers since 2022-03 (14 of them on the first month), the prospects later.
  const customers = fresh.filter((a) => !a.prospect);
  customers.forEach((a, i) => {
    a.customer_since =
      i < 14
        ? "2022-03-01"
        : addMonths("2022-04-01", Math.floor(((i - 14) * 30) / 48));
  });
  fresh
    .filter((a) => a.prospect)
    .forEach((a, i) => (a.customer_since = addMonths("2023-01-01", i)));
  fresh.sort(
    (a, b) =>
      a.customer_since.localeCompare(b.customer_since) ||
      a.name.localeCompare(b.name),
  );
  fresh.forEach((a, i) => (a.account_id = `ACC-${2001 + i}`));
  for (const a of fresh) {
    const { domain: _d, prospect: _p, ...row } = a;
    t.accounts.push(row);
  }
  const domainOfAccount = new Map(
    t.accounts.map((a) => [
      a.account_id,
      fresh.find((f) => f.account_id === a.account_id)?.domain ??
        t.contacts
          .find((c) => c.account_id === a.account_id)
          .email.split("@")[1],
    ]),
  );
  const prospects = fresh.filter((a) => a.prospect).map((a) => a.account_id);

  const usedNames = new Set(t.contacts.map((c) => c.full_name));
  const usedEmails = new Set(t.contacts.map((c) => c.email));
  let contactSeq = 6001;
  const makeContact = (account_id, role) => {
    for (;;) {
      const first = pick(FIRST),
        last = pick(LAST),
        full_name = `${first} ${last}`;
      const email =
        `${first}.${last}`.toLowerCase().replace(/[^a-z.]/g, "") +
        "@" +
        domainOfAccount.get(account_id);
      if (usedNames.has(full_name) || usedEmails.has(email)) continue;
      usedNames.add(full_name);
      usedEmails.add(email);
      return {
        contact_id: `CON-${contactSeq++}`,
        account_id,
        full_name,
        title: pick(TITLES[role]),
        email,
        role,
      };
    }
  };
  for (const a of fresh)
    for (const role of ["Champion", "Economic buyer"])
      t.contacts.push(makeContact(a.account_id, role));

  // P13 hub: one account holds a quarter of all contacts.
  const hub = t.accounts.find((a) => a.name === "Pemberton Medical Equipment");
  const hubHas = t.contacts.filter(
    (c) => c.account_id === hub.account_id,
  ).length;
  const hubAdds = Math.round((0.25 * t.contacts.length - hubHas) / 0.75);
  for (let i = 0; i < hubAdds; i++)
    t.contacts.push(
      makeContact(
        hub.account_id,
        weighted({ User: 50, Admin: 20, Champion: 20, "Economic buyer": 10 }),
      ),
    );

  // P6: the contacts_extra table, which the eval's second version maps.
  t.contacts_extra = [];
  const mappable = t.accounts.filter((a) => a.account_id !== hub.account_id);
  for (let i = 0; i < 100; i++) {
    const c = makeContact(pick(mappable).account_id, pick(Object.keys(TITLES)));
    t.contacts_extra.push({ ...c, contact_id: `CON-${8001 + i}` });
  }

  // ------------------------------------------------ Subscriptions

  const accountsNow = accountById();
  const eligible = fresh.filter((a) => !a.prospect);
  const planFor = (segment) =>
    segment === "Enterprise"
      ? "Enterprise"
      : segment === "Mid-market"
        ? "Growth"
        : rand() < 0.65
          ? "Starter"
          : "Growth";
  const PRICE = { Starter: 29, Growth: 49 };
  let subSeq = 6001;
  const newSub = (account, started_on, ended_on, cancel_reason) => {
    const plan = planFor(account.segment);
    const seats =
      plan === "Starter"
        ? int(3, 25)
        : plan === "Growth"
          ? int(10, 140)
          : int(250, 800);
    const price = PRICE[plan] ?? int(36, 44);
    // P9: the Growth plan's discounts are far above every other plan's.
    const discount =
      plan === "Starter"
        ? 0
        : plan === "Growth"
          ? pick([25, 30, 35])
          : pick([0, 5, 10, 15]);
    const term = plan === "Enterprise" ? pick([12, 24, 36]) : 12;
    const monthly = seats * price * (1 - discount / 100);
    let term_end = "";
    if (!ended_on) {
      let end = started_on;
      while (end <= TODAY) end = addMonths(end, term);
      term_end = addDays(end, -1);
    }
    const row = {
      subscription_id: `SUB-${subSeq++}`,
      account_id: account.account_id,
      plan,
      seats,
      price_per_seat_usd: money(price),
      discount_pct: discount,
      monthly_amount_usd: money(monthly),
      billing: plan === "Enterprise" ? "quarterly" : "monthly",
      status: ended_on ? "canceled" : "active",
      started_on,
      term_months: term,
      current_term_end: term_end,
      ended_on: ended_on ?? "",
      cancel_reason: cancel_reason ?? "",
      segment: account.segment,
    };
    t.subscriptions.push(row);
    return row;
  };
  const CANCEL = [
    "Switched to a competitor",
    "Business closed",
    "Budget cuts",
    "Merged into another customer",
    "Moved to in-house tooling",
  ];
  const monthCount = () => {
    const by = {};
    for (const s of t.subscriptions)
      by[s.started_on.slice(0, 7)] = (by[s.started_on.slice(0, 7)] ?? 0) + 1;
    return by;
  };

  // P7 (Simpson): subscriptions ending in each 30-day window. Up overall,
  // and all of the rise is among the SMB accounts.
  const ENDED_TARGET = {
    3: { SMB: 40, "Mid-market": 35, Enterprise: 25 },
    2: { SMB: 40, "Mid-market": 35, Enterprise: 25 },
    1: { SMB: 40, "Mid-market": 35, Enterprise: 25 },
    0: { SMB: 110, "Mid-market": 35, Enterprise: 25 },
  };
  const startsBalance = monthCount();
  const SERIES_FROM = "2022-03-01";
  let rr = 0;
  for (const k of [3, 2, 1, 0])
    for (const segment of Object.keys(ENDED_TARGET[k])) {
      const have = t.subscriptions.filter(
        (s) => s.segment === segment && s.ended_on && inWin(s.ended_on, k),
      ).length;
      const pool = eligible.filter((a) => a.segment === segment);
      for (let i = 0; i < ENDED_TARGET[k][segment] - have; i++) {
        const account = pool[rr++ % pool.length];
        const ended_on = addDays(W[k][0], (i * 7) % 30);
        const first =
          account.customer_since > SERIES_FROM
            ? account.customer_since
            : SERIES_FROM;
        const months = monthsFrom(
          first,
          addMonths(ended_on.slice(0, 7) + "-01", -3),
        );
        const month = months.reduce((a, b) =>
          (startsBalance[b.slice(0, 7)] ?? 0) <
          (startsBalance[a.slice(0, 7)] ?? 0)
            ? b
            : a,
        );
        startsBalance[month.slice(0, 7)] =
          (startsBalance[month.slice(0, 7)] ?? 0) + 1;
        newSub(account, month, ended_on, pick(CANCEL));
      }
    }

  // P16 (recent departure): subscriptions started each month, flat and
  // seasonal since 2022-03, the last three complete months 40% above season.
  const LAST_MONTHS = ["2026-07-01", "2026-08-01", "2026-09-01"];
  const startsTarget = {};
  for (const m of monthsFrom(SERIES_FROM, "2026-09-01")) {
    const level = 20 * season(m, 0.2) * (LAST_MONTHS.includes(m) ? 1.4 : 1);
    startsTarget[m.slice(0, 7)] = Math.round(level) + int(-1, 1);
  }
  for (const m of monthsFrom(SERIES_FROM, "2026-09-01")) {
    const have = t.subscriptions.filter(
      (s) => s.started_on.slice(0, 7) === m.slice(0, 7),
    ).length;
    const need = startsTarget[m.slice(0, 7)] - have;
    if (need < 0)
      throw new Error(
        `${m}: ${have} subscriptions start, ${startsTarget[m.slice(0, 7)]} wanted`,
      );
    const pool = eligible.filter((a) => a.customer_since <= m);
    for (let i = 0; i < need; i++) {
      const account =
        pool[(i + monthsBetween(SERIES_FROM, m) * 7) % pool.length];
      // Some end before the windows (on the 1st of a month), so P7's counts stay as set.
      const ends = m <= "2025-11-01" && rand() < 0.4;
      const ended_on = ends
        ? addMonths(m, int(3, monthsBetween(m, "2026-06-01")))
        : undefined;
      newSub(account, m, ended_on, ended_on ? pick(CANCEL) : undefined);
    }
  }
  t.subscriptions.sort(
    (a, b) =>
      a.started_on.localeCompare(b.started_on) ||
      a.subscription_id.localeCompare(b.subscription_id),
  );

  // ------------------------------------------------ Invoices

  const shippedSubs = rows.subscriptions.filter((s) => s.status !== "canceled");
  const subOfInvoice = Object.fromEntries(
    t.subscriptions.map((s) => [s.subscription_id, s]),
  );
  let invSeq = 70001;
  const invoice = (sub, issued_on, due_on, amount, status, paid_on) => {
    const row = {
      invoice_id: `INV-${invSeq++}`,
      subscription_id: sub?.subscription_id ?? "",
      account_id: sub?.account_id,
      issued_on,
      due_on,
      amount_usd: money(amount),
      status,
      paid_on,
    };
    t.invoices.push(row);
    return row;
  };
  const small = (i) => 25 + ((i * 37) % 90);
  // The documents are about these four.
  const keyAccounts = new Set(
    t.accounts
      .filter((a) =>
        [
          "Pinecrest Home Health",
          "Halvorsen Freight",
          "Brightmoor Facilities",
          "Sable Solar",
        ].includes(a.name),
      )
      .map((a) => a.account_id),
  );

  // P2: overdue invoices (issued and due the same day) per window.
  const OVERDUE_TARGET = { 3: 150, 2: 150, 1: 150, 0: 240 };
  for (const k of [3, 2, 1, 0]) {
    const have = t.invoices.filter(
      (v) => v.status === "overdue" && inWin(v.issued_on, k),
    ).length;
    for (let i = 0; i < OVERDUE_TARGET[k] - have; i++) {
      const sub = shippedSubs[(i * 5 + k) % shippedSubs.length];
      const day = addDays(W[k][0], i % 30);
      invoice(sub, day, day, small(i), "overdue", "");
    }
  }

  // P10: days from issue to payment, for invoices paid in the last window
  // against those paid in the one before, +40%.
  const paidIn = (k) =>
    t.invoices.filter((v) => v.paid_on && inWin(v.paid_on, k));
  const delay = (v) => daysBetween(v.issued_on, v.paid_on);
  const N10 = 80;
  const cycle = [8, 9, 10, 11, 12];
  const issuedAndPaid = (k, delays) =>
    delays.forEach((d, i) => {
      const paid = addDays(W[k][0], 1 + ((i * 7) % 29));
      const sub = shippedSubs[(i * 3 + k) % shippedSubs.length];
      const issued = addDays(paid, -d);
      invoice(sub, issued, addDays(issued, 14), small(i), "paid", paid);
    });
  issuedAndPaid(
    1,
    Array.from({ length: N10 }, (_, i) => cycle[i % cycle.length]),
  );
  const before = paidIn(1).map(delay);
  const wantSum =
    Math.round(1.4 * mean(before) * (paidIn(0).length + N10)) -
    sum(paidIn(0).map(delay));
  const base = Math.floor(wantSum / N10),
    extra = wantSum - base * N10;
  // Whole days, a little spread: pairs of rows differ by one day either way.
  const slow = Array.from(
    { length: N10 },
    (_, i) => base + (i < extra ? 1 : 0),
  );
  for (let i = 0; i + 1 < N10; i += 2)
    if (slow[i + 1] > 1) {
      slow[i]++;
      slow[i + 1]--;
    }
  issuedAndPaid(0, slow);

  // P12: credit notes tied to no subscription.
  for (let i = 0; i < 400; i++) {
    const account = t.accounts[i % rows.accounts.length];
    const day = addDays("2025-11-03", (i * 13) % 200);
    const row = invoice(null, day, day, small(i) / 5, "credit", "");
    row.account_id = account.account_id;
  }

  // P1: one account's subscription holds 38% of all invoice amounts.
  const total = () => sum(t.invoices.map((v) => Number(v.amount_usd)));
  const single = (id) =>
    t.subscriptions.filter((s) => s.account_id === id).length === 1;
  const big = rows.subscriptions.find(
    (s) =>
      s.billing === "quarterly" &&
      s.status === "active" &&
      single(s.account_id) &&
      !keyAccounts.has(s.account_id) &&
      accountsNow[s.account_id].name !== "Pemberton Medical Equipment",
  );
  const bigSub = subOfInvoice[big.subscription_id];
  const bigInvoices = t.invoices.filter(
    (v) => v.subscription_id === bigSub.subscription_id,
  );
  const others = total() - sum(bigInvoices.map((v) => Number(v.amount_usd)));
  const perInvoice = ((0.38 / 0.62) * others) / bigInvoices.length;
  const monthlyNow = Number(bigSub.monthly_amount_usd);
  bigSub.seats = Math.floor((bigSub.seats * perInvoice) / monthlyNow);
  bigSub.monthly_amount_usd = money(
    bigSub.seats *
      Number(bigSub.price_per_seat_usd) *
      (1 - bigSub.discount_pct / 100),
  );
  for (const v of bigInvoices) v.amount_usd = bigSub.monthly_amount_usd;
  const bigTotal = sum(bigInvoices.map((v) => Number(v.amount_usd)));
  // One overage invoice makes the share exact to the cent.
  const topUp = (0.38 * (others + bigTotal) - bigTotal) / 0.62;
  invoice(bigSub, "2026-10-15", "2026-10-29", topUp, "open", "");
  t.invoices.sort(
    (a, b) =>
      a.issued_on.localeCompare(b.issued_on) ||
      a.invoice_id.localeCompare(b.invoice_id),
  );

  // ------------------------------------------------ Tickets

  // P14: monthly tickets since 2022-03: a ramp in 2022, then +25% a year
  // from 2023-01, with the year's season.
  const TICKET_MONTHS = monthsFrom("2022-03-01", "2026-09-01");
  // The year's rise in the curve; the shipped months' own tickets run above
  // it, so it is set under 25% for the fitted growth to come out at 25%.
  const GROWTH = 1.215;
  const ticketTarget = (m, i) =>
    Math.round(
      (m < "2023-01-01"
        ? 15 * (0.3 + (0.7 * i) / 9)
        : 15 * GROWTH ** (monthsBetween("2023-01-01", m) / 12)) *
        season(m, 0.25),
    ) + int(-1, 1);
  let ticketSeq = 10001;
  const cat = {
    Scheduling: 25,
    "Dispatch and routing": 20,
    "Mobile app": 20,
    Integrations: 12,
    Billing: 8,
    Reporting: 10,
  };
  const contactsByAccount = {};
  for (const c of t.contacts) (contactsByAccount[c.account_id] ??= []).push(c);
  TICKET_MONTHS.forEach((m, i) => {
    const have = t.support_tickets.filter(
      (x) => x.opened_at.slice(0, 7) === m.slice(0, 7),
    ).length;
    const pool = t.accounts.filter((a) => a.customer_since <= m);
    for (let n = 0; n < ticketTarget(m, i) - have; n++) {
      const account = pick(pool);
      const category = weighted(cat);
      const opened_at = stamp(
        addDays(m, int(0, 27)),
        int(14, 23) * 60 + int(0, 59),
      );
      const priority = weighted({ low: 20, normal: 55, high: 20, urgent: 5 });
      t.support_tickets.push({
        ticket_id: `T-${ticketSeq++}`,
        account_id: account.account_id,
        requester_id: pick(contactsByAccount[account.account_id]).contact_id,
        opened_at,
        closed_at: shift(opened_at, int(...HOURS[priority])),
        priority,
        status: "solved",
        category,
        subject: pick(SUBJECTS[category]),
      });
    }
  });
  t.support_tickets.sort(
    (a, b) =>
      a.opened_at.localeCompare(b.opened_at) ||
      a.ticket_id.localeCompare(b.ticket_id),
  );
  // P4: tickets closed before they were opened. 6 now, 24 a week later.
  const breakable = shuffled(
    t.support_tickets.filter(
      (x) =>
        Number(x.ticket_id.slice(2)) >= 10001 && x.opened_at >= "2026-05-01",
    ),
  );
  const breakTicket = (x) => (x.closed_at = shift(x.opened_at, -26));
  breakable.slice(0, 6).forEach(breakTicket);

  // ------------------------------------------------ Usage and renewals

  // P5: usage stops 45 days before the anchor, in September: the shipped rows
  // end with 2026-09, a month whose end was 27 days before the anchor (still
  // arriving) and is 34 days before the week after's data end (stopped).
  const renewalDue = (s) =>
    s.status !== "canceled" &&
    s.current_term_end !== "" &&
    s.current_term_end <= addDays(TODAY, 90);
  // P8: renewals due soon; for the first eight with usage (the documents'
  // accounts excepted) usage is falling.
  const fall = t.subscriptions
    .filter(
      (s) =>
        renewalDue(s) &&
        !keyAccounts.has(s.account_id) &&
        t.product_usage.some((u) => u.account_id === s.account_id),
    )
    .slice(0, 8);
  for (const s of fall) {
    const own = t.product_usage
      .filter((u) => u.account_id === s.account_id)
      .sort((a, b) => a.month.localeCompare(b.month));
    own.forEach(
      (u, i) =>
        (u.active_users = Math.max(
          1,
          Math.round(own[0].active_users * 0.95 ** (i + 2)),
        )),
    );
  }

  // ------------------------------------------------ The week after

  const anchorTables = t;
  const plus = clone(t);
  // P3: the prospects grow into Enterprise.
  const flipped = prospects;
  flipped.forEach((id, i) => {
    const a = plus.accounts.find((x) => x.account_id === id);
    a.employees = 1000 + ((i * 55) % 1500);
    a.segment = "Enterprise";
  });
  // P4: 18 more import glitches.
  const byId = Object.fromEntries(
    plus.support_tickets.map((x) => [x.ticket_id, x]),
  );
  for (const x of breakable.slice(6, 24)) {
    const y = byId[x.ticket_id];
    y.closed_at = shift(y.opened_at, -26);
  }
  // The week's own business: November's invoices, and a few new tickets.
  const shipped = new Set(rows.subscriptions.map((s) => s.subscription_id));
  let novSeq = 80001;
  for (const s of plus.subscriptions) {
    if (!shipped.has(s.subscription_id) || s.status === "canceled") continue;
    const quarterly = s.billing === "quarterly";
    if (quarterly && monthsBetween(s.started_on, "2026-11-01") % 3) continue;
    plus.invoices.push({
      invoice_id: `INV-${novSeq++}`,
      subscription_id: s.subscription_id,
      account_id: s.account_id,
      issued_on: "2026-11-01",
      due_on: addDays("2026-11-01", quarterly ? 30 : 14),
      amount_usd: money(Number(s.monthly_amount_usd) * (quarterly ? 3 : 1)),
      status: "open",
      paid_on: "",
    });
  }
  for (let i = 0; i < 6; i++) {
    const account = plus.accounts[(i * 7) % rows.accounts.length];
    const category = weighted(cat);
    plus.support_tickets.push({
      ticket_id: `T-${12001 + i}`,
      account_id: account.account_id,
      requester_id: pick(contactsByAccount[account.account_id]).contact_id,
      opened_at: stamp(addDays("2026-10-28", i), 15 * 60),
      closed_at: "",
      priority: "normal",
      status: "open",
      category,
      subject: pick(SUBJECTS[category]),
    });
  }

  // ------------------------------------------------ Measures

  const measure = (x) => {
    const out = {};
    const invoicesTotal = sum(x.invoices.map((v) => Number(v.amount_usd)));
    const bySub = {};
    for (const v of x.invoices)
      if (v.subscription_id)
        bySub[v.subscription_id] =
          (bySub[v.subscription_id] ?? 0) + Number(v.amount_usd);
    const [topSub, topAmount] = Object.entries(bySub).sort(
      (a, b) => b[1] - a[1],
    )[0];
    const subs = Object.fromEntries(
      x.subscriptions.map((s) => [s.subscription_id, s]),
    );
    out.P1 = {
      expected: "found",
      family: "concentration",
      account_id: subs[topSub].account_id,
      subscription_id: topSub,
      share_of_all_invoice_amount: round(topAmount / invoicesTotal, 4),
      share_of_linked_invoice_amount: round(
        topAmount / sum(Object.values(bySub)),
        4,
      ),
      invoice_amount_total: round(invoicesTotal, 2),
      top_amount: round(topAmount, 2),
    };

    const overdue = [0, 1, 2, 3].map(
      (k) =>
        x.invoices.filter(
          (v) => v.status === "overdue" && inWin(v.issued_on, k),
        ).length,
    );
    out.P2 = {
      expected: "found",
      family: "segment_trend",
      type: "Invoice",
      prop: "status",
      value: "overdue",
      window_prop: "issued_on",
      windows: W.map((w, k) => ({ from: w[0], to: w[1], overdue: overdue[k] })),
      overdue_by_due_on: [0, 1, 2, 3].map(
        (k) =>
          x.invoices.filter((v) => v.status === "overdue" && inWin(v.due_on, k))
            .length,
      ),
      relative_change_vs_prior_mean: round(
        overdue[0] / mean(overdue.slice(1)) - 1,
        4,
      ),
      z_vs_prior_mean: round(
        (overdue[0] - mean(overdue.slice(1))) /
          Math.sqrt(overdue[0] + mean(overdue.slice(1))),
        3,
      ),
    };

    const seg = {};
    for (const a of x.accounts) seg[a.segment] = (seg[a.segment] ?? 0) + 1;
    out.P3 = {
      expected: "found",
      family: "mix",
      type: "Account",
      prop: "segment",
      n: x.accounts.length,
      counts: seg,
      enterprise_share: round(seg.Enterprise / x.accounts.length, 4),
      // the Accounts a load holds: the table's and the CRM file's, which have no segment
      loaded_n: x.accounts.length + CRM_ONLY,
      loaded_enterprise_share: round(
        seg.Enterprise / (x.accounts.length + CRM_ONLY),
        4,
      ),
    };

    const breaks = x.support_tickets.filter(
      (y) => y.closed_at && y.closed_at < y.opened_at,
    ).length;
    out.P4 = {
      expected: "found",
      family: "breaks",
      constraint: "ticket_closed_after_opened",
      breaks,
      tickets: x.support_tickets.length,
      share: round(breaks / x.support_tickets.length, 4),
    };

    const months = x.product_usage.map((u) => u.month).sort();
    const newest = months.at(-1);
    const end = addDays(addMonths(newest + "-01", 1), -1);
    out.P5 = {
      expected: "found",
      family: "freshness",
      type: "MonthlyUsage",
      prop: "month",
      newest_month: newest,
      days_before_anchor_from_month_start: daysBetween(newest + "-01", TODAY),
      days_before_anchor_from_month_end: daysBetween(end, TODAY),
      days_before_week_on_from_month_end: daysBetween(end, addDays(TODAY, 7)),
      rows: x.product_usage.length,
    };

    out.P6 = {
      expected: "suppressed",
      family: "volume",
      type: "Contact",
      note: "a version change maps contacts_extra, so Contact jumps with no data change: the source-change guard suppresses it",
      contacts_before: x.contacts.length,
      contacts_after_v2: x.contacts.length + x.contacts_extra.length,
      contacts_extra: x.contacts_extra.length,
    };

    const ended = (k, g) =>
      x.subscriptions.filter(
        (s) => s.ended_on && inWin(s.ended_on, k) && (!g || s.segment === g),
      ).length;
    const groups = ["SMB", "Mid-market", "Enterprise"];
    const endedAll = [0, 1, 2, 3].map((k) => ended(k));
    const delta = endedAll[0] - mean(endedAll.slice(1));
    out.P7 = {
      expected: "retargeted",
      family: "trend",
      type: "Subscription",
      window_prop: "ended_on",
      segment_prop: "segment",
      windows: W.map((w, k) => ({
        from: w[0],
        to: w[1],
        ended: endedAll[k],
        by_segment: Object.fromEntries(groups.map((g) => [g, ended(k, g)])),
      })),
      relative_change_vs_prior_mean: round(
        endedAll[0] / mean(endedAll.slice(1)) - 1,
        4,
      ),
      z_vs_prior_mean: round(
        delta / Math.sqrt(endedAll[0] + mean(endedAll.slice(1))),
        3,
      ),
      share_of_delta_by_segment: Object.fromEntries(
        groups.map((g) => [
          g,
          round(
            (ended(0, g) - mean([1, 2, 3].map((k) => ended(k, g)))) / delta,
            4,
          ),
        ]),
      ),
    };

    const due = x.subscriptions.filter(renewalDue);
    const usageOf = (id) =>
      x.product_usage
        .filter((u) => u.account_id === id)
        .sort((a, b) => a.month.localeCompare(b.month));
    const atRisk = due.filter((s) => {
      const u = usageOf(s.account_id);
      return u.length >= 3 && u.at(-1).active_users <= 0.85 * u[0].active_users;
    });
    out.P8 = {
      expected: "found",
      family: "flags",
      rule: "renewal_due",
      kind: "decision",
      today: TODAY,
      renewal_due: due.length,
      renewal_due_ids: due.map((s) => s.subscription_id),
      at_risk: atRisk.length,
      at_risk_ids: atRisk.map((s) => s.subscription_id),
      note: "removing a renewal_due subscription's current_term_end (or its status) removes the flag: the verified removal flip",
    };

    const plans = {};
    for (const s of x.subscriptions)
      (plans[s.plan] ??= []).push(s.discount_pct);
    const per = Object.entries(plans).map(([plan, v]) => ({
      plan,
      n: v.length,
      mean: round(mean(v), 3),
      var_samp: round(varSamp(v), 3),
      z_vs_rest: round(
        welch(
          v,
          Object.entries(plans)
            .filter(([p]) => p !== plan)
            .flatMap(([, w]) => w),
        ),
        3,
      ),
    }));
    out.P9 = {
      expected: "found",
      family: "outlier",
      type: "Subscription",
      prop: "discount_pct",
      by: "plan",
      groups: per,
      outlier_plan: per.sort((a, b) => b.z_vs_rest - a.z_vs_rest)[0].plan,
    };

    const spanIn = (k) =>
      x.invoices.filter((v) => v.paid_on && inWin(v.paid_on, k)).map(delay);
    const s0 = spanIn(0),
      s1 = spanIn(1);
    out.P10 = {
      expected: "found",
      family: "cycle_time",
      type: "Invoice",
      from: "issued_on",
      to: "paid_on",
      window_prop: "paid_on",
      current: {
        n: s0.length,
        mean_days: round(mean(s0), 3),
        var_samp: round(varSamp(s0), 3),
      },
      prior: {
        n: s1.length,
        mean_days: round(mean(s1), 3),
        var_samp: round(varSamp(s1), 3),
      },
      relative_change: round(mean(s0) / mean(s1) - 1, 4),
      welch_z: round(welch(s0, s1), 3),
    };

    out.P11 = {
      expected: "found",
      family: "source_gap",
      type: "Account",
      source: "crm_accounts.csv",
      against: "accounts",
      stated_by_crm_only: CRM_ONLY,
      accounts_rows: x.accounts.length,
      crm_rows: x.accounts.length + CRM_ONLY,
      gap_share_of_crm: round(CRM_ONLY / (x.accounts.length + CRM_ONLY), 4),
    };

    const lacking = x.invoices.filter((v) => !v.subscription_id).length;
    out.P12 = {
      expected: "found",
      family: "coverage",
      type: "Invoice",
      link: "invoice_for",
      lacking,
      invoices: x.invoices.length,
      share: round(lacking / x.invoices.length, 4),
    };

    const perAccount = {};
    for (const c of x.contacts)
      perAccount[c.account_id] = (perAccount[c.account_id] ?? 0) + 1;
    const [hubId, hubN] = Object.entries(perAccount).sort(
      (a, b) => b[1] - a[1],
    )[0];
    out.P13 = {
      expected: "found",
      family: "hub",
      type: "Contact",
      link: "contact_at",
      account_id: hubId,
      contacts_at_hub: hubN,
      contacts: x.contacts.length,
      share: round(hubN / x.contacts.length, 4),
      accounts_with_contacts: Object.keys(perAccount).length,
    };

    const perMonth = {};
    for (const y of x.support_tickets) {
      const m = y.opened_at.slice(0, 7);
      perMonth[m] = (perMonth[m] ?? 0) + 1;
    }
    const complete = TICKET_MONTHS.map((m) => perMonth[m.slice(0, 7)] ?? 0);
    const fitFrom = TICKET_MONTHS.findIndex((m) => m === "2023-01-01");
    const ys = complete.slice(fitFrom).map((n) => Math.log(n));
    const xs = ys.map((_, i) => i);
    const slope =
      sum(xs.map((v, i) => (v - mean(xs)) * (ys[i] - mean(ys)))) /
      sum(xs.map((v) => (v - mean(xs)) ** 2));
    out.P14 = {
      expected: "long_trend insight via seasonal Kendall",
      family: "long_trend",
      type: "Ticket",
      prop: "opened_at",
      grain: "month",
      first_month: "2022-03",
      growth_since: "2023-01",
      monthly: Object.fromEntries(
        TICKET_MONTHS.map((m, i) => [m.slice(0, 7), complete[i]]),
      ),
      last_12_vs_prior_12: round(
        sum(complete.slice(-12)) / sum(complete.slice(-24, -12)) - 1,
        4,
      ),
      fitted_annual_growth_since_2023_01: round(Math.exp(slope * 12) - 1, 4),
      current_month_partial: perMonth["2026-10"] ?? 0,
    };

    const starts = {};
    for (const s of x.subscriptions)
      starts[s.started_on.slice(0, 7)] =
        (starts[s.started_on.slice(0, 7)] ?? 0) + 1;
    const startSeries = TICKET_MONTHS.map((m) => starts[m.slice(0, 7)] ?? 0);
    const lastThree = ["2026-07", "2026-08", "2026-09"].map((m) => {
      const same = ["2022", "2023", "2024", "2025"].map(
        (y) => starts[`${y}-${m.slice(5)}`] ?? 0,
      );
      return {
        month: m,
        started: starts[m],
        seasonal_median: median(same),
        ratio: round(starts[m] / median(same), 3),
      };
    });
    out.P16 = {
      expected: "SeriesShift registered on the anchor load",
      family: "long_trend",
      type: "Subscription",
      prop: "started_on",
      grain: "month",
      monthly: Object.fromEntries(
        TICKET_MONTHS.map((m, i) => [m.slice(0, 7), startSeries[i]]),
      ),
      last_three_complete_months: lastThree,
      note: "the history of the three later completed months is written by the Go history golden, not here",
    };
    return out;
  };

  // ------------------------------------------------ Files

  const evalSchema = {};
  for (const [name, def] of Object.entries(schema)) {
    evalSchema[name] = def;
    if (name === "contacts")
      evalSchema.contacts_extra = {
        key: ["contact_id"],
        refs: { account_id: "accounts" },
      };
  }
  const header = (what) => [
    `-- Acme Corp's eval database ${what}: the sample company with the planted golden set.`,
    "-- Written by scripts/sample-company.mjs --plant; edit that, not this.",
  ];
  const csvCell = (v) =>
    /[",\n]/.test(v) ? `"${String(v).replaceAll('"', '""')}"` : v;
  const crm = [
    ...t.accounts.map((a) => [a.account_id, a.name, a.industry, a.country]),
    ...Array.from({ length: CRM_ONLY }, (_, i) => {
      const { name, industry } = makeCompany();
      return [`ACC-${9001 + i}`, name, industry, pick(Object.keys(CITIES))];
    }),
  ];
  const csv =
    [
      "account_id,name,industry,country",
      ...crm.map((r) => r.map(csvCell).join(",")),
    ].join("\n") + "\n";

  const acme = JSON.parse(
    readFileSync(
      join(import.meta.dirname, "..", "backend", "sample", "acme.json"),
      "utf8",
    ),
  );
  const version = (withExtra) => {
    const bundle = clone(acme);
    const sortedProps = (line, add) => {
      const props = [...line.matchAll(/(\w+) = ("[^"]*")/g)].map((m) => [
        m[1],
        m[2],
      ]);
      return (
        "{ " +
        [...props, ...add]
          .sort((a, b) => a[0].localeCompare(b[0]))
          .map(([k, v]) => `${k} = ${v}`)
          .join(", ") +
        " }"
      );
    };
    const edit = (ontology, mappings) => {
      const o = ontology.replace(
        /(\[types\.Subscription\]\n(?:.*\n)*?props = )(\{[^\n]*\})/,
        (_, head, line) =>
          head +
          sortedProps(line, [
            ["plan", '"string"'],
            ["segment", '"string"'],
          ]),
      );
      let m = mappings.replace(
        /(\[mappings\.subscriptions\.bind\.subscription\]\n(?:.*\n)*?props = )(\{[^\n]*\})/,
        (_, head, line) =>
          head +
          sortedProps(line, [
            ["plan", '"plan"'],
            ["segment", '"segment"'],
          ]),
      );
      const crmMapping = `[mappings.crm_accounts]
source = "{{table:crm_accounts}}"
row_key = ["account_id"]

[mappings.crm_accounts.bind.account]
type = "Account"
key = { account_id = { field = "account_id", transform = ["upper"] } }
missing = "create"

`;
      const extraMapping = `[mappings.contacts_extra]
source = "{{table:contacts_extra}}"
row_key = ["contact_id"]
links = [
  { link = "contact_at", from = "contact", to = "account" },
]

[mappings.contacts_extra.bind.account]
type = "Account"
key = { account_id = { field = "account_id", transform = ["upper"] } }
missing = "report"

[mappings.contacts_extra.bind.contact]
type = "Contact"
key = { contact_id = { field = "contact_id", transform = ["upper"] } }
missing = "create"

`;
      m = m.replace(
        "[extractions.customer_documents]\n",
        crmMapping +
          (withExtra ? extraMapping : "") +
          "[extractions.customer_documents]\n",
      );
      return [o, m];
    };
    [bundle.ontology_toml, bundle.mappings_toml] = edit(
      acme.ontology_toml,
      acme.mappings_toml,
    );
    [bundle.draft.ontology_toml, bundle.draft.mappings_toml] = [
      bundle.ontology_toml,
      bundle.mappings_toml,
    ];
    return JSON.stringify(bundle, null, 2) + "\n";
  };

  const anchorPlants = measure(anchorTables);
  const plusPlants = measure(plus);
  const planted = {
    generator: "scripts/sample-company.mjs --plant",
    anchor: TODAY,
    files: {
      "anchor.sql":
        "the database at the anchor: every plant but the week's changes (P3, P4)",
      "anchor+7d.sql":
        "the same database a week later: P3, P4 and a week's ordinary business",
      "crm_accounts.csv":
        "eval-only table file, mapped to Account by both eval versions (P11)",
      "eval-v1.json":
        "acme.json plus Subscription.plan and .segment and the crm_accounts mapping; loaded on anchor.sql",
      "eval-v2.json":
        "eval-v1 plus the contacts_extra mapping (P6); loaded on anchor+7d.sql",
    },
    windows: Object.fromEntries(
      W.map((w, k) => [`W${k}`, { from: w[0], to_exclusive: w[1] }]),
    ),
    plants: {
      anchor: anchorPlants,
      "anchor+7d": {
        P3: plusPlants.P3,
        P4: plusPlants.P4,
        P6: plusPlants.P6,
      },
    },
    changes: {
      P3: {
        enterprise_share_shift_pp: round(
          (plusPlants.P3.enterprise_share - anchorPlants.P3.enterprise_share) *
            100,
          2,
        ),
        loaded_enterprise_share_shift_pp: round(
          (plusPlants.P3.loaded_enterprise_share -
            anchorPlants.P3.loaded_enterprise_share) *
            100,
          2,
        ),
        flipped_accounts: flipped,
      },
      P4: {
        breaks_before: anchorPlants.P4.breaks,
        breaks_after: plusPlants.P4.breaks,
      },
    },
    notes: [
      "numbers are measured from the finished tables, not from what the generator aimed at",
      "P5: usage is monthly, so 'stops 45 d before the anchor' (2026-09-12) is the newest month, 2026-09, ending 27 d before the anchor and 34 d before a week on: the freshness rule needs a baseline whose newest was within 30 d, which only the anchor's load is",
      "P7 and P9 group by Subscription.plan and .segment, which only the eval versions map",
    ],
  };

  return {
    files: {
      "anchor.sql": dump(evalSchema, anchorTables, header("at the anchor")),
      "anchor+7d.sql": dump(
        evalSchema,
        plus,
        header("a week after the anchor"),
      ),
      "crm_accounts.csv": csv,
      "eval-v1.json": version(false),
      "eval-v2.json": version(true),
      "planted.json": JSON.stringify(planted, null, 2) + "\n",
    },
    summary: `${anchorTables.accounts.length} accounts, ${anchorTables.contacts.length} contacts, ${anchorTables.subscriptions.length} subscriptions, ${anchorTables.invoices.length} invoices, ${anchorTables.support_tickets.length} tickets, ${anchorTables.product_usage.length} usage rows`,
  };
}
