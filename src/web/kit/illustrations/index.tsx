import { useId, type CSSProperties } from "react";
import { usePreview } from "../hooks";
import { cx } from "../util";
import { ILLUSTRATIONS } from "./geometry";
import type { IllustrationMatrix } from "./types";

export type IllustrationName = keyof typeof ILLUSTRATIONS;

// The skill's canvas, the region every occlusion mask covers.
const W = 240,
  H = 180;

/**
 * A small monochrome line drawing of one object (the line-illustrations
 * skill's style), for a first run, a wait or a caught-up state: never for an
 * error. It draws in the text's family color (--hf-illustration), at three
 * tones, and is decoration only (aria-hidden): the words beside it say what
 * it shows. Where motion is welcome and outside a page preview, the pen
 * draws it once as it mounts, then its dot grid, if any, switches on.
 */
export function Illustration({
  name,
  height = 72,
  className,
}: {
  name: IllustrationName;
  // Its height in px (CSS may set another); the width follows its drawing.
  height?: number;
  className?: string;
}) {
  const g = ILLUSTRATIONS[name],
    id = "hf-ill" + useId().replace(/[^\w-]/g, ""),
    animate = !usePreview(),
    paths = g.paths;
  return (
    <svg
      aria-hidden
      focusable="false"
      viewBox={g.viewBox}
      className={cx("hf-illustration", animate && "is-animated", className)}
      style={{ "--hf-ill-h": `${height}px` } as CSSProperties}
      fill="none"
      stroke="currentColor"
      strokeWidth={1}
      strokeLinecap="round"
      strokeLinejoin="round"
      shapeRendering="geometricPrecision"
    >
      <defs>
        {paths.map((p, i) => {
          // Every later solid silhouette hides this path where it covers it.
          const front = paths.slice(i + 1).filter((q) => q.occludes);
          return (
            front.length > 0 && (
              <mask
                key={i}
                id={`${id}-o${i}`}
                maskUnits="userSpaceOnUse"
                x={0}
                y={0}
                width={W}
                height={H}
                style={{ maskType: "luminance" }}
              >
                <rect width={W} height={H} fill="white" stroke="none" />
                {front.map((q, k) => (
                  <path
                    key={k}
                    d={q.d}
                    fill="black"
                    stroke="black"
                    vectorEffect="non-scaling-stroke"
                  />
                ))}
              </mask>
            )
          );
        })}
        {animate &&
          paths.map((p, i) => (
            // The pen: a wide copy of the path whose dash runs along it in
            // drawing units, so the visible line keeps its pixel width.
            <mask
              key={i}
              id={`${id}-r${i}`}
              maskUnits="userSpaceOnUse"
              x={-40}
              y={-40}
              width={W + 80}
              height={H + 80}
            >
              <path
                d={p.d}
                pathLength={1}
                stroke="white"
                strokeWidth={4}
                className="hf-ill-pen"
                style={
                  {
                    "--t": `${p.draw[0]}s`,
                    "--d": `${p.draw[1]}s`,
                  } as CSSProperties
                }
              />
            </mask>
          ))}
      </defs>
      {paths.map((p, i) => {
        const occluded = paths.slice(i + 1).some((q) => q.occludes);
        const line = (
          <path
            d={p.d}
            vectorEffect="non-scaling-stroke"
            className={`hf-ill-${p.tone}`}
            mask={occluded ? `url(#${id}-o${i})` : undefined}
          />
        );
        return animate ? (
          <g key={i} mask={`url(#${id}-r${i})`}>
            {line}
          </g>
        ) : (
          <g key={i}>{line}</g>
        );
      })}
      {"matrix" in g && <Matrix m={g.matrix} seed={name} />}
    </svg>
  );
}

// Deterministic noise, so a drawing's grid twinkles the same way each time.
function rng(seed: string) {
  let h = 2166136261;
  for (const c of seed) h = Math.imul(h ^ c.charCodeAt(0), 16777619);
  return () => {
    h = Math.imul(h ^ (h >>> 15), 2246822507);
    h = Math.imul(h ^ (h >>> 13), 3266489909);
    return ((h ^= h >>> 16) >>> 0) / 4294967296;
  };
}

// The drawing's one animated detail: `twinkle` (each dot glows at its own
// pace: something live) or `wave` (a diagonal sweep: something under way).
// Still, it rests at its dim base.
function Matrix({ m, seed }: { m: IllustrationMatrix; seed: string }) {
  const rand = rng(seed),
    f = (v: number) => Math.round(v * 100) / 100,
    wave = f(2.4 / (m.cols + m.rows)),
    dots = [];
  for (let w = 0; w < m.rows; w++)
    for (let c = 0; c < m.cols; c++) {
      let style: Record<string, string>;
      if (m.mode === "twinkle") {
        const b = f(0.1 + rand() * 0.3),
          p = f(rand() < 0.35 ? 0.85 + rand() * 0.15 : b + 0.15),
          T = f(1.6 + rand() * 2.2);
        style = {
          "--b": `${b}`,
          "--p": `${p}`,
          "--T": `${T}s`,
          "--o": `${f(-rand() * T)}s`,
        };
      } else
        style = {
          "--b": "0.12",
          "--p": "1",
          "--T": "2.4s",
          "--o": `${f((c + w) * wave - 2.4)}s`,
        };
      dots.push(
        <circle
          key={`${w}-${c}`}
          cx={f(m.x + c * m.pitch)}
          cy={f(m.y + w * m.pitch)}
          r={m.r}
          className="hf-ill-dot"
          style={style as CSSProperties}
        />,
      );
    }
  return (
    <g
      className={`hf-ill-matrix hf-ill-matrix--${m.mode}`}
      fill="currentColor"
      stroke="none"
      transform={`matrix(${m.affine.join(" ")})`}
      style={{ "--at": `${m.at}s` } as CSSProperties}
    >
      {dots}
    </g>
  );
}
