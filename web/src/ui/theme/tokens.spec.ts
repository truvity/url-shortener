/**
 * The token file against the UI contract: the names it must define, the
 * contrast of the pairs the page puts together, the values no theme may change,
 * and that no colour is written down anywhere else.
 */
import { readdirSync, readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const read = (path: string) => readFileSync(new URL(path, import.meta.url), "utf8");
const css = read("./tokens.css").replace(/\/\*[\s\S]*?\*\//g, "");

/** The declarations of the first `:root` block after `from`. */
function block(from: string): Record<string, string> {
  const start = css.indexOf(":root", css.indexOf(from));
  const body = css.slice(css.indexOf("{", start) + 1, css.indexOf("}", start));
  return Object.fromEntries(
    [...body.matchAll(/(--ui-[\w-]+):\s*([^;]+);/g)].map((m) => [m[1] as string, (m[2] as string).trim()]),
  );
}

const light = block(":root");
const dark = { ...light, ...block("prefers-color-scheme: dark") };
const reduced = block("prefers-reduced-motion");

const STATUS = ["danger", "warning", "success", "info"];
const COLOURS = [
  "canvas",
  "surface",
  "surface-raised",
  "text",
  "text-muted",
  "border",
  "border-strong",
  "accent",
  "on-accent",
  "selected",
  "focus",
  ...STATUS,
  ...STATUS.map((s) => `${s}-surface`),
].map((c) => `--ui-color-${c}`);

/** WCAG 2.2 relative luminance of a `#rrggbb` colour. */
function luminance(hex: string): number {
  const channel = (i: number) => {
    const c = Number.parseInt(hex.slice(i, i + 2), 16) / 255;
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * channel(1) + 0.7152 * channel(3) + 0.0722 * channel(5);
}

function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x) as [number, number];
  return (hi + 0.05) / (lo + 0.05);
}

const GROUNDS = ["canvas", "surface", "surface-raised", "selected"];
const TEXT: [string, string][] = [
  ...["text", "text-muted", "accent", ...STATUS].flatMap((fg) =>
    GROUNDS.map((bg): [string, string] => [fg, bg]),
  ),
  ...STATUS.flatMap((s): [string, string][] =>
    [s, "text", "text-muted", "accent"].map((fg) => [fg, `${s}-surface`]),
  ),
  ["on-accent", "accent"],
];
const EDGES: [string, string][] = ["border-strong", "focus"].flatMap((fg) =>
  GROUNDS.map((bg): [string, string] => [fg, bg]),
);

describe.each([
  ["light", light],
  ["dark", dark],
])("the %s scheme", (_scheme, tokens) => {
  const colour = (name: string) => tokens[`--ui-color-${name}`] as string;

  it("states every colour as a plain value", () => {
    for (const name of COLOURS) expect(tokens[name], name).toMatch(/^#[0-9a-f]{6}$/);
  });

  it.each(TEXT)("reads %s on %s at 4.5:1", (fg, bg) => {
    expect(contrast(colour(fg), colour(bg))).toBeGreaterThanOrEqual(4.5);
  });

  it.each(EDGES)("shows %s against %s at 3:1", (fg, bg) => {
    expect(contrast(colour(fg), colour(bg))).toBeGreaterThanOrEqual(3);
  });
});

describe("what a theme may not change", () => {
  it("keeps the spacing steps", () => {
    const steps = [1, 2, 3, 4, 5, 6, 7].map((n) => light[`--ui-space-${n}`]);
    expect(steps).toEqual(["4px", "8px", "12px", "16px", "24px", "32px", "48px"]);
  });

  it("has no text smaller than 0.75rem", () => {
    const sizes = Object.entries(light).filter(([name]) => name.startsWith("--ui-text-"));
    expect(sizes).toHaveLength(6);
    for (const [, size] of sizes) expect(Number.parseFloat(size)).toBeGreaterThanOrEqual(0.75);
  });

  it("keeps the sizes and widths", () => {
    expect(light).toMatchObject({
      "--ui-size-target": "44px",
      "--ui-size-focus": "2px",
      "--ui-height-bar": "56px",
      "--ui-width-content": "72rem",
      "--ui-width-text": "62ch",
      "--ui-width-nav": "16rem",
    });
  });

  it("moves for at most 300 ms, and not at all when asked", () => {
    for (const name of ["--ui-motion-fast", "--ui-motion-base"]) {
      expect(Number.parseFloat(light[name] as string)).toBeLessThanOrEqual(300);
      expect(reduced[name]).toBe("0ms");
    }
  });
});

describe("the page's own source", () => {
  const folder = new URL("../", import.meta.url);
  const sources = (readdirSync(folder, { recursive: true }) as string[]).filter(
    (f) => /\.tsx?$/.test(f) && !/\.spec\.tsx?$/.test(f),
  );

  it("writes no colour down outside the token file", () => {
    expect(sources.length).toBeGreaterThan(5);
    for (const file of sources) {
      const text = readFileSync(new URL(file, folder), "utf8");
      expect(text, file).not.toMatch(/#[0-9a-fA-F]{3,8}\b|\b(rgba?|hsla?|oklch)\(/);
    }
  });
});
