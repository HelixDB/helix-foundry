// Where focus goes when a dialog or the command palette closes
// (.agents/skills/focus-flow): back to what opened it, else the nearest
// sensible place, never <body>. Safari doesn't focus a clicked button, so the
// trigger is remembered from the press that opened the surface, not only from
// document.activeElement.

const CONTROL =
  'button, a[href], input, select, textarea, summary, [role^="menuitem"], [role="option"], [role="tab"], [role="treeitem"], [role="row"], [tabindex]';
export const FOCUSABLE =
  'button:not(:disabled), a[href], input:not(:disabled):not([type="hidden"]), select:not(:disabled), textarea:not(:disabled), summary, [tabindex]:not([tabindex="-1"])';
// The items a list is made of: when one goes, focus moves to the same
// control in the next item, else the previous.
const ITEM = 'li, [role="row"], [role="treeitem"], [role="listitem"]';
// The regions focus falls back to, by their heading.
const REGION =
  'section, [role="region"], form, nav, aside, ul, ol, [role="list"], [role="grid"], [role="tree"], table, dialog';

let press: { el: HTMLElement; at: number } | null = null;
// The control the last pointer press, or Enter or Space, was on.
function watchPresses() {
  if (typeof document === "undefined" || watchPresses.on) return;
  watchPresses.on = true;
  const record = (e: Event) => {
    const el = (e.target as Element | null)?.closest?.<HTMLElement>(CONTROL);
    if (el) press = { el, at: performance.now() };
  };
  document.addEventListener("pointerdown", record, true);
  document.addEventListener(
    "keydown",
    (e) => (e.key === "Enter" || e.key === " ") && record(e),
    true,
  );
}
watchPresses.on = false;

/**
 * The control pressed within the last second, as what most likely opened a
 * surface that just mounted. A shortcut or a route opens none: a surface
 * then has no origin to come from.
 */
export function pressedControl() {
  watchPresses();
  return press && performance.now() - press.at < 1000 && press.el.isConnected
    ? press.el
    : null;
}

const usable = (el: Element | null | undefined): el is HTMLElement =>
  el instanceof HTMLElement &&
  el.isConnected &&
  !el.matches(":disabled") &&
  !el.closest("[inert]") &&
  el.getClientRects().length > 0;

/**
 * Focuses `el` without scrolling; one that can't take focus (a heading, a
 * region) is made focusable for the visit, until it loses it, and marked
 * `data-focus-visit`, which draws no ring (workspace.css): it is no control.
 */
export function focusVisit(el: HTMLElement) {
  if (!el.matches(FOCUSABLE) && !el.hasAttribute("tabindex")) {
    el.tabIndex = -1;
    el.dataset.focusVisit = "";
    el.addEventListener(
      "blur",
      () => {
        el.removeAttribute("tabindex");
        delete el.dataset.focusVisit;
      },
      { once: true },
    );
  }
  el.focus({ preventScroll: true });
}

/**
 * Remembers, as `surface` opens, what opened it, and gives back `restore`,
 * which puts focus back there when it closes: the trigger while it is still
 * there and can take focus; else the same control rendered again (its `id`
 * or `data-focus-key`); else `fallback()`; else the same control in the next
 * item of its list, else the previous; else the heading of the nearest region
 * still on screen; else the page's heading. Focus the reader moved elsewhere
 * on purpose meanwhile stays.
 */
export function rememberFocus(
  surface: Element,
  fallback?: () => HTMLElement | null,
) {
  watchPresses();
  const active = document.activeElement,
    trigger =
      active instanceof HTMLElement &&
      active !== document.body &&
      !surface.contains(active)
        ? active
        : pressedControl(),
    key = trigger?.id || trigger?.dataset.focusKey,
    item = trigger?.closest<HTMLElement>(ITEM) ?? null,
    siblings = item?.parentElement
      ? [...item.parentElement.children].filter(
          (c): c is HTMLElement => c !== item && c.matches(ITEM),
        )
      : [],
    after = siblings.filter(
      (c) =>
        item!.compareDocumentPosition(c) & Node.DOCUMENT_POSITION_FOLLOWING,
    ),
    before = siblings.filter((c) => !after.includes(c)).reverse(),
    // Where the trigger sat among its item's controls, and its name.
    controls = (el: Element) => [
      ...el.querySelectorAll<HTMLElement>(FOCUSABLE),
    ],
    index = item && trigger ? controls(item).indexOf(trigger) : -1,
    name = (el: Element) =>
      el.getAttribute("aria-label")?.split(" ")[0] ?? el.textContent?.trim(),
    ancestors: HTMLElement[] = [];
  let n = trigger?.parentElement;
  while (n && n !== document.body) {
    ancestors.push(n);
    n = n.parentElement;
  }
  // The control in another item that is the trigger's twin: the same name's
  // first word ("Remove Ada" for "Remove Alan"), else the same place.
  const twin = (other: HTMLElement) => {
    const all = controls(other).filter(usable);
    return (
      all.find(
        (c) => c.tagName === trigger!.tagName && name(c) === name(trigger!),
      ) ??
      all[index] ??
      (usable(other) && other.matches(FOCUSABLE) ? other : all[0])
    );
  };
  const pick = (): HTMLElement | null => {
    if (usable(trigger)) return trigger;
    const again = key
      ? (document.getElementById(key) ??
        document.querySelector(`[data-focus-key="${CSS.escape(key)}"]`))
      : null;
    if (usable(again)) return again;
    const given = fallback?.();
    if (given?.isConnected) return given;
    if (item)
      for (const other of [...after, ...before])
        if (other.isConnected && other.getClientRects().length) {
          const found = twin(other);
          if (found) return found;
        }
    for (const n of ancestors)
      if (n.isConnected && n.getClientRects().length && !n.closest("[inert]")) {
        if (n.matches("main")) break;
        if (n.matches(REGION))
          return n.querySelector<HTMLElement>("h1, h2, h3, h4") ?? n;
      }
    return (
      document.querySelector<HTMLElement>("main h1") ??
      document.querySelector<HTMLElement>("main")
    );
  };
  return {
    trigger,
    restore() {
      const now = document.activeElement;
      if (
        now instanceof HTMLElement &&
        now !== document.body &&
        now !== active &&
        now !== trigger &&
        now.isConnected &&
        !surface.contains(now)
      )
        return;
      const target = pick();
      if (target) focusVisit(target);
    },
  };
}
