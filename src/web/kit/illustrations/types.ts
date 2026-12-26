// The geometry of one line illustration, as scripts/illustrations.mjs writes
// it: the line-illustrations skill's paths on its 240 × 180 canvas.
export type IllustrationTone = "highlight" | "primary" | "secondary";
export type IllustrationPath = {
  d: string;
  tone: IllustrationTone;
  // A closed solid silhouette: earlier paths hide behind it.
  occludes: boolean;
  // When the pen draws it: [start, duration] in seconds.
  draw: readonly [number, number];
};
// The one animated detail: a small dot grid laid on a face of the object.
export type IllustrationMatrix = {
  mode: "twinkle" | "wave";
  x: number;
  y: number;
  cols: number;
  rows: number;
  pitch: number;
  r: number;
  affine: readonly [number, number, number, number, number, number];
  // Seconds after the drawing starts that the grid switches on.
  at: number;
};
export type IllustrationGeometry = {
  subject: string;
  viewBox: string;
  paths: readonly IllustrationPath[];
  matrix?: IllustrationMatrix;
};
