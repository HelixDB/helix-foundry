// Apps' built-in browsers (X, LinkedIn, Instagram, …), told by their
// User-Agent. Their web views can drop the sign-in's cookie on the way to
// WorkOS and back, and Google refuses to sign in inside them, so the sign-in
// page leads with the email form, which never leaves the site, and offers
// Google, and the page, in the phone's browser. Each app adds its own token to
// the system web view's User-Agent; an Android web view without one still
// says `; wv)`. An iOS web view without a token looks like Safari, so it
// isn't told.

/** The app whose browser a page is in: a fixed vocabulary for analytics. */
export type InApp =
  | "x"
  | "linkedin"
  | "facebook"
  | "messenger"
  | "instagram"
  | "threads"
  | "tiktok"
  | "snapchat"
  | "pinterest"
  | "line"
  | "wechat"
  | "webview";

export type InAppBrowser = {
  app: InApp;
  /** How the app names itself to the reader; null for an unknown web view. */
  name: string | null;
  /** Android opens Chrome by an intent link, iOS Safari by its scheme. */
  os: "ios" | "android" | "other";
};

// First match wins: Messenger, Instagram and Threads also say FBAV.
const APPS: readonly { app: InApp; name: string | null; ua: RegExp }[] = [
  { app: "messenger", name: "Messenger", ua: /FBAN\/Messenger|MessengerFor/ },
  { app: "instagram", name: "Instagram", ua: /\bInstagram\b/ },
  { app: "threads", name: "Threads", ua: /\bBarcelona\b/ },
  { app: "facebook", name: "Facebook", ua: /\bFB(?:AN|AV|_IAB|IOS)\b/ },
  { app: "x", name: "X", ua: /\bTwitter(?!bot)/ },
  { app: "linkedin", name: "LinkedIn", ua: /\bLinkedInApp\b/ },
  {
    app: "tiktok",
    name: "TikTok",
    ua: /\b(?:musical_ly|trill)_|BytedanceWebview|\bTikTok\b/,
  },
  { app: "snapchat", name: "Snapchat", ua: /\bSnapchat\b/ },
  { app: "pinterest", name: "Pinterest", ua: /\bPinterest\b/ },
  { app: "line", name: "LINE", ua: /\bLine\/\d/ },
  { app: "wechat", name: "WeChat", ua: /\bMicroMessenger\b/ },
  { app: "webview", name: null, ua: /\bAndroid\b.*; wv\)/ },
];

/**
 * The in-app browser `userAgent` comes from, or null for a browser of its own.
 *
 * @example
 * inAppBrowser("… Mobile Safari/537.36 TwitterAndroid"); // { app: "x", name: "X", os: "android" }
 * inAppBrowser("… Version/18.0 Mobile/15E148 Safari/604.1"); // null
 */
export function inAppBrowser(userAgent: string): InAppBrowser | null {
  const found = APPS.find(({ ua }) => ua.test(userAgent));
  if (!found) return null;
  return {
    app: found.app,
    name: found.name,
    os: /\biP(?:hone|ad|od)\b/.test(userAgent)
      ? "ios"
      : /\bAndroid\b/.test(userAgent)
        ? "android"
        : "other",
  };
}

/**
 * Whether `userAgent` is a phone's, its own browser or an app's: every
 * phone browser says `Mobi` (Mobile Safari, Chrome's `Mobile`, Firefox's
 * `Mobile;`), and a tablet's or a computer's doesn't, but for an iPad's app
 * web views (`iPad` and `Mobile/15E148`), which are left out by name. (An
 * iPad's Safari says it is a Mac.) The sign-in page asks a phone for an
 * email to remind its visitor to try Foundry on a computer (./remind.tsx).
 *
 * @example
 * isPhone("Mozilla/5.0 (iPhone; CPU iPhone OS 17_1 like Mac OS X) … Mobile/15E148 Twitter for iPhone/10.2"); // true
 * isPhone("Mozilla/5.0 (iPad; CPU OS 17_1 like Mac OS X) … Mobile/15E148 [LinkedInApp]/9.29.6406"); // false
 * isPhone("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) … Chrome/158.0.0.0 Safari/537.36"); // false
 */
export const isPhone = (userAgent: string) =>
  /\bMobi/.test(userAgent) && !/\biPad\b/.test(userAgent);

/**
 * An Android intent link that opens `url` in Chrome: apps' web views hand
 * `intent:` links to the system rather than load them. A phone without
 * Chrome loads `fallback` instead (`S.browser_fallback_url`), where the app
 * honours it, rather than opening the Play Store; pass a page that is safe
 * to load in the app's own browser.
 *
 * @example
 * const login = new URL("https://foundry.helix-db.com/login?return_to=%2Fask");
 * chromeIntent(login, login);
 * // "intent://foundry.helix-db.com/login?return_to=%2Fask#Intent;scheme=https;package=com.android.chrome;S.browser_fallback_url=https%3A%2F%2Ffoundry.helix-db.com%2Flogin%3Freturn_to%3D%252Fask;end"
 */
export function chromeIntent(url: URL, fallback: URL): string {
  return `intent://${url.host}${url.pathname}${url.search}#Intent;scheme=${url.protocol.slice(0, -1)};package=com.android.chrome;S.browser_fallback_url=${encodeURIComponent(fallback.href)};end`;
}

/**
 * A link that opens `url` in Safari from an iOS app's web view (iOS 17 and
 * later). An app may swallow the scheme, so offer the copied link beside it.
 *
 * @example
 * safariLink(new URL("https://foundry.helix-db.com/login?return_to=%2Fask"));
 * // "x-safari-https://foundry.helix-db.com/login?return_to=%2Fask"
 */
export function safariLink(url: URL): string {
  return `x-safari-${url.href}`;
}
