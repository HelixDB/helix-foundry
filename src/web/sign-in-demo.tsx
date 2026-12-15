import { useId, useState, type CSSProperties } from "react";
import { FileText, Pause, RotateCcw, Sparkles } from "lucide-react";
import { IconButton, sourceMark } from "./kit";
import { useCurrentTheme } from "./shell/theme";

// The sign-in page's mini-demo (sign-in-landing.tsx): four sources join into
// one graph around a customer, then a question is answered with a citation
// on every line. Drawn with CSS only (sign-in-landing.css): the markup is
// the finished frame, and the animations, declared only where the reader
// allows motion, build it up and settle on it again after two and a half
// loops. The figure is named by a caption that says the same in words; the
// drawing itself is hidden from assistive tech.

/** The four sources, their records and the rows a citation lights. */
const sources = [
  { key: "postgres", name: "Postgres", record: "usage", hue: 1 },
  { key: "stripe", name: "Stripe", record: "invoice", hue: 2 },
  { key: "slack", name: "Slack", record: "person", hue: 5 },
  { key: "upload", name: "Docs", record: "contract", hue: 3 },
] as const;

/** Each answer line and the sources its chip cites. */
const answer = [
  { text: "Northstar’s usage fell 32%", chip: "Postgres", cites: [0] },
  { text: "An invoice is 21 days overdue", chip: "Stripe", cites: [1] },
  { text: "Its champion is leaving", chip: "Slack +1", cites: [2, 3] },
] as const;

// The typing in sign-in-landing.css takes one step a character: keep its
// steps() at this length.
const QUESTION = "Which renewals are at risk?";

// Rows of the graph's lane, in the drawing's units (viewBox 334 × 84).
const rowY = [12, 32, 52, 72];
const HUB_Y = 42;

export const DEMO_CAPTION =
  "Example: Postgres, Stripe, Slack and documents join into one graph around a customer, Northstar. Asked “Which renewals are at risk?”, Foundry answers that Northstar’s usage fell 32%, an invoice is 21 days overdue and its champion is leaving, and cites a source for each.";

export function SignInDemo() {
  const id = useId(),
    theme = useCurrentTheme();
  // `run` restarts the animations (a new stage); `playing` false shows the
  // finished frame at once, and turns the button into Play.
  const [run, setRun] = useState(0),
    [playing, setPlaying] = useState(true);
  // The source a chip cites, by the chip's index, for its light's delay.
  const litBy = sources.map((_, i) =>
    answer.findIndex((a) => (a.cites as readonly number[]).includes(i)),
  );
  return (
    <figure
      className="hf-demo"
      aria-labelledby={`${id}-caption`}
      data-still={playing ? undefined : ""}
    >
      <figcaption id={`${id}-caption`} className="hf-sr-only">
        {DEMO_CAPTION}
      </figcaption>
      <div
        key={run}
        className="hf-demo-stage"
        aria-hidden
        onAnimationEnd={(e) => {
          // The hub's pop is the last of the third loop to end.
          if (e.animationName === "hf-demo-hub") setPlaying(false);
        }}
      >
        <svg
          className="hf-demo-graph"
          viewBox="0 0 334 84"
          role="presentation"
          focusable="false"
        >
          {sources.map((s, i) => {
            const y = rowY[i],
              mark = sourceMark(s.key, theme),
              lit = { "--i": i, "--lit": litBy[i] } as CSSProperties;
            return (
              <g key={s.key} style={lit}>
                <rect
                  className="hf-demo-src"
                  x={0}
                  y={y - 10}
                  width={78}
                  height={20}
                  rx={6}
                />
                <rect
                  className="hf-demo-tile"
                  x={3}
                  y={y - 8}
                  width={16}
                  height={16}
                  rx={4}
                />
                {mark.url ? (
                  <image
                    href={mark.url}
                    x={5.5}
                    y={y - 5.5}
                    width={11}
                    height={11}
                  />
                ) : (
                  <g transform={`translate(5.5 ${y - 5.5})`}>
                    <FileText size={11} className="hf-demo-icon" />
                  </g>
                )}
                <text className="hf-demo-src-name" x={25} y={y + 3.5}>
                  {s.name}
                </text>
                <path
                  className="hf-demo-edge"
                  d={`M82 ${y} H118`}
                  pathLength={1}
                />
                <g className="hf-demo-rec">
                  <rect x={120} y={y - 9} width={70} height={18} rx={9} />
                  <circle
                    cx={130}
                    cy={y}
                    r={3}
                    fill={`var(--hf-type-${s.hue})`}
                  />
                  <text x={138} y={y + 3.5}>
                    {s.record}
                  </text>
                </g>
                <path
                  className="hf-demo-link"
                  d={`M190 ${y} C216 ${y} 214 ${HUB_Y} 240 ${HUB_Y}`}
                  pathLength={1}
                />
              </g>
            );
          })}
          <g className="hf-demo-hub">
            <rect x={240} y={HUB_Y - 11} width={92} height={22} rx={11} />
            <text x={286} y={HUB_Y + 4} textAnchor="middle">
              Northstar
            </text>
          </g>
        </svg>
        <div className="hf-demo-chat">
          <p className="hf-demo-q">
            <span className="hf-demo-avatar">
              <Sparkles size={10} />
            </span>
            <span className="hf-demo-q-text">{QUESTION}</span>
          </p>
          {answer.map((a, i) => {
            const mark = sourceMark(sources[a.cites[0]].key, theme);
            return (
              <p
                key={a.chip}
                className="hf-demo-line"
                style={{ "--i": i } as CSSProperties}
              >
                <span>{a.text}</span>
                <span className="hf-demo-chip">
                  {mark.url ? (
                    <img src={mark.url} alt="" />
                  ) : (
                    <mark.Icon size={10} />
                  )}
                  {a.chip}
                </span>
              </p>
            );
          })}
        </div>
      </div>
      <div className="hf-demo-foot">
        <span aria-hidden>Example</span>
        <IconButton
          className="hf-demo-toggle"
          size="sm"
          variant="ghost"
          label={playing ? "Stop the demo" : "Play the demo"}
          icon={playing ? Pause : RotateCcw}
          onClick={() => {
            if (playing) return setPlaying(false);
            setRun((r) => r + 1);
            setPlaying(true);
          }}
        />
      </div>
    </figure>
  );
}
