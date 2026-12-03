import localFont from "next/font/local";

/**
 * Helix Mono (github.com/HelixDB/helix-mono, OFL 1.1: fonts/helix-mono/OFL.txt),
 * self-hosted by next/font: every piece of the app's text. Its variable,
 * `--font-helix-mono`, feeds the font tokens (`--hf-font-*`, workspace.css);
 * a root layout puts it on <html>.
 *
 * Only the faces the CSS asks for, each preloaded so it is in before the
 * client-only app paints: 400, 500, 600 and 700, and 400 italic. The CSS's
 * in-between weights draw with a face by CSS's font matching: 350 with 400,
 * 450 with 500, 550 with 600 and 650 with 700. A heavier italic (bold
 * emphasis in a rendered Markdown document) is the browser's bold made from
 * 400 italic: rare enough not to preload a face for. Each file is cut to the
 * Latin script and the punctuation, arrows and symbols the app writes
 * (U+0000-024F, U+0300-036F, U+1E00-1EFF, U+2000-206F, the block elements
 * U+2580-259F, such as the streaming caret's ▍, and a few signs), about
 * 15 KB a face; any other character falls back to the system
 * monospace. Without the metric-adjusted
 * Arial next/font adds by default, workspace.css's `ui-monospace, Menlo, …`
 * is the fallback, so a late face swaps one monospace for another and text
 * keeps its wrapping.
 */
export const helixMono = localFont({
  src: [
    {
      path: "./fonts/helix-mono/HelixMono-Regular.woff2",
      weight: "400",
      style: "normal",
    },
    {
      path: "./fonts/helix-mono/HelixMono-Italic.woff2",
      weight: "400",
      style: "italic",
    },
    {
      path: "./fonts/helix-mono/HelixMono-Medium.woff2",
      weight: "500",
      style: "normal",
    },
    {
      path: "./fonts/helix-mono/HelixMono-SemiBold.woff2",
      weight: "600",
      style: "normal",
    },
    {
      path: "./fonts/helix-mono/HelixMono-Bold.woff2",
      weight: "700",
      style: "normal",
    },
  ],
  variable: "--font-helix-mono",
  display: "swap",
  adjustFontFallback: false,
});
