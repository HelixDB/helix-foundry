import type { Metadata, Viewport } from "next";
import type { ReactNode } from "react";
import { THEME_BACKGROUNDS, THEME_BOOT } from "@/shared/theme";
import { FONT_BOOT } from "@/shared/font";
import { fontVariables } from "@/web/fonts";
import { SLACK_RETURN_BOOT } from "@/web/areas/workspace/slack-return";
import { SIDEBAR_WIDTH_BOOT } from "@/web/shell/sidebar-width";
import { Telemetry } from "@/web/telemetry";
// Global styles, in helix-foundry's order (apps/web/src/main.tsx).
import "@/web/style.css";
import "@/web/minimal.css";
import "@/web/workspace.css";
import "@/web/kit/kit.css";
import "@/web/shell/shell.css";

export const metadata: Metadata = {
  title: "Helix Foundry",
  description:
    "Connect your data, explore relationships and get answers with sources. Powered by HelixDB.",
  robots: { index: false, follow: false },
};

// System follows these; shell/theme.ts rewrites them for an explicit choice.
export const viewport: Viewport = {
  width: "device-width",
  initialScale: 1,
  themeColor: [
    {
      media: "(prefers-color-scheme: light)",
      color: THEME_BACKGROUNDS.light,
    },
    { media: "(prefers-color-scheme: dark)", color: THEME_BACKGROUNDS.dark },
  ],
};

// THEME_BOOT, FONT_BOOT and SIDEBAR_WIDTH_BOOT set data-theme, data-font and
// the sidebar's width on <html> before first paint, so the server's <html>
// differs from the DOM React hydrates: suppressHydrationWarning. Helix Mono,
// Geist and Geist Mono are self-hosted by next/font (src/web/fonts.ts; only
// Helix Mono preloaded); their variables feed the font tokens
// (src/web/workspace.css).
export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="en" className={fontVariables} suppressHydrationWarning>
      <head>
        <script
          dangerouslySetInnerHTML={{
            __html: THEME_BOOT + FONT_BOOT + SIDEBAR_WIDTH_BOOT,
          }}
        />
        {/* Slack's and Helix's returns leave the URL before the tracker or
            the app reads it. */}
        <script dangerouslySetInnerHTML={{ __html: SLACK_RETURN_BOOT }} />
      </head>
      <body>
        {children}
        <Telemetry />
      </body>
    </html>
  );
}
