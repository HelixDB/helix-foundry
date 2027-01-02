// The addresses into a person's Gmail: a thread, which Founder's answers and
// steps link to, and their drafts and sent mail, which an email Founder
// drafted links to. Foundry builds it from the account and the thread's id, never
// from an email's own links, so nothing written in an email can become a
// link: not another site, and not a compose address that offers a prefilled
// email. It carries the person's own address, so it shows only as
// GMAIL_LINK_TEXT, never as itself (the tracker records a link's text).

/**
 * A thread of the account `authuser` names, and nothing else: no other view,
 * query or fragment. Backend gmail.IsThreadLink's pattern; both read
 * backend/gmail/testdata/links.json.
 */
const THREAD =
  /^https:\/\/mail\.google\.com\/mail\/\?authuser=[A-Za-z0-9._%+-]{1,320}#all\/[0-9a-f]{1,32}$/;

/** What every link into Gmail reads as. */
export const GMAIL_LINK_TEXT = "Open in Gmail";

/**
 * Whether `raw` is, exactly as written, a link to one of the person's Gmail
 * threads as the backend writes one.
 *
 * @example
 * isGmailThreadLink("https://mail.google.com/mail/?authuser=ada%40example.com#all/18c2f0"); // true
 * isGmailThreadLink("https://mail.google.com/mail/?view=cm&to=eve%40example.com"); // false
 * isGmailThreadLink("https://mail.google.com.example.com/mail/?authuser=ada%40example.com#all/18c2"); // false
 */
export const isGmailThreadLink = (raw: string): boolean => THREAD.test(raw);

const FOLDER =
  /^https:\/\/mail\.google\.com\/mail\/\?authuser=[A-Za-z0-9._%+-]{1,320}#(drafts|sent)$/;

/**
 * Whether `raw` is, exactly as the backend writes one (gmail.DraftsLink,
 * gmail.SentLink), a link to that folder of the person's Gmail.
 *
 * @example
 * isGmailFolderLink("https://mail.google.com/mail/?authuser=ada%40example.com#sent", "sent"); // true
 * isGmailFolderLink("https://mail.google.com/mail/?authuser=ada%40example.com#sent", "drafts"); // false
 */
export const isGmailFolderLink = (
  raw: string,
  folder: "drafts" | "sent",
): boolean => FOLDER.exec(raw)?.[1] === folder;
