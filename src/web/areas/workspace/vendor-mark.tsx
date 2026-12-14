import "./vendor-mark.css";
import { Sparkles, type LucideIcon } from "lucide-react";
import type { Vendor } from "./ai-api";

const VENDOR_MARKS: Record<Vendor, { src: string; name: string }> = {
  claude: { src: "/providers/claude.svg", name: "Claude" },
  openai: { src: "/providers/openai.svg", name: "OpenAI" },
  cohere: { src: "/providers/cohere.svg", name: "Cohere" },
};

/**
 * Whose model one is: its maker's mark, else `fallback` (Founder's). Named
 * by its maker, unless `decorative` where the text beside it names the
 * model already.
 */
export function VendorMark({
  vendor,
  fallback: Fallback = Sparkles,
  decorative = false,
}: {
  vendor?: Vendor;
  fallback?: LucideIcon;
  decorative?: boolean;
}) {
  const mark = vendor && VENDOR_MARKS[vendor];
  if (!mark)
    return (
      <span className="wk-vendor" aria-hidden>
        <Fallback size={11} />
      </span>
    );
  const named = decorative
    ? { "aria-hidden": true as const }
    : { role: "img", "aria-label": mark.name, title: mark.name };
  return (
    <span className="wk-vendor is-logo" {...named}>
      {vendor === "openai" ? (
        <span className="wk-vendor-openai" />
      ) : (
        <img src={mark.src} alt="" width={12} height={12} />
      )}
    </span>
  );
}
