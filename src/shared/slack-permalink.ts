// A Slack message's permalink: the one address off Foundry's own site that
// Founder's answers link to (the dock's text, a Slack search's step).
// Everything else a model writes stays text, so a prompt injection can't
// send the person elsewhere or leak what it read through an address.

/**
 * https on a workspace's host (<name>.slack.com, or
 * <name>.enterprise.slack.com in a Grid org), the path
 * /archives/<conversation>/p<digits>, and nothing else: no credentials,
 * port, query, fragment or escape. Backend slack.ParsePermalink's pattern.
 */
const PERMALINK =
  /^https:\/\/[a-z0-9][a-z0-9-]{0,62}\.(?:enterprise\.)?slack\.com\/archives\/[CDG][A-Z0-9]{1,31}\/p[0-9]{1,20}$/;

/**
 * Whether `raw` is, exactly as written, a Slack message permalink as the
 * backend writes one (slack.ParsePermalink's canonical form): anything
 * else, however close (another host, http, a query, upper case in the
 * host), is not, so it never becomes a link.
 *
 * @example
 * isSlackPermalink("https://acme.slack.com/archives/C0SALES01/p1765000000000100"); // true
 * isSlackPermalink("https://acme.slack.com.evil.example/archives/C0SALES01/p1"); // false
 * isSlackPermalink("https://acme.slack.com/archives/C0SALES01/p1?thread_ts=1"); // false
 */
export const isSlackPermalink = (raw: string): boolean => PERMALINK.test(raw);
