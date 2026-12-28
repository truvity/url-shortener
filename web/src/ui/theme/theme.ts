/**
 * The component library's theme, built from the tokens in tokens.css and
 * holding no value of its own.
 *
 * `nativeColor` lets the library take `var(…)` where it would otherwise want a
 * literal colour to compute with. The library sees one colour scheme: light and
 * dark are the tokens' business, switched by the system's preference in CSS,
 * so anything the library would derive from "light or dark" is overridden here.
 */
import { createTheme } from "@mui/material/styles";

const v = (name: string): string => `var(--ui-${name})`;

/** A palette entry with every shade stated, so nothing is computed from a variable. */
const tone = (main: string, contrast: string) => ({
  main,
  light: main,
  dark: main,
  contrastText: contrast,
});

const onAccent = v("color-on-accent");

const severity = (name: "error" | "warning" | "info" | "success", token: string) => ({
  props: { severity: name, variant: "standard" as const },
  style: {
    backgroundColor: v(`color-${token}-surface`),
    color: v("color-text"),
    "& .MuiAlert-icon": { color: v(`color-${token}`) },
  },
});

/** Buttons and switches grow to the target size on a touch screen. */
const TOUCH = "@media (pointer: coarse)";

export const theme = createTheme({
  cssVariables: { nativeColor: true, disableCssColorScheme: true },
  palette: {
    primary: tone(v("color-accent"), onAccent),
    error: tone(v("color-danger"), v("color-surface")),
    warning: tone(v("color-warning"), v("color-surface")),
    info: tone(v("color-info"), v("color-surface")),
    success: tone(v("color-success"), v("color-surface")),
    background: { default: v("color-canvas"), paper: v("color-surface") },
    text: {
      primary: v("color-text"),
      secondary: v("color-text-muted"),
      disabled: v("color-text-muted"),
    },
    divider: v("color-border"),
    action: { active: v("color-text-muted"), hover: v("color-selected"), selected: v("color-selected") },
  },
  typography: {
    fontFamily: v("font-sans"),
    h1: { fontFamily: v("font-display"), fontSize: v("text-xl"), fontWeight: 600, lineHeight: 1.25 },
    h2: { fontFamily: v("font-display"), fontSize: v("text-lg"), fontWeight: 600, lineHeight: 1.3 },
    button: { textTransform: "none", fontWeight: 600 },
  },
  // The library's unit: --ui-space-2 is one step of it.
  spacing: 8,
  shape: { borderRadius: 10 },
  transitions: {
    duration: {
      shortest: 120,
      shorter: 160,
      short: 200,
      standard: 200,
      complex: 300,
      enteringScreen: 200,
      leavingScreen: 160,
    },
  },
  components: {
    MuiButton: {
      defaultProps: { disableElevation: true },
      styleOverrides: { root: { [TOUCH]: { minHeight: v("size-target") } } },
    },
    MuiPaper: { styleOverrides: { root: { backgroundImage: "none" } } },
    MuiLink: { styleOverrides: { root: { color: v("color-accent") } } },
    MuiTableCell: { styleOverrides: { root: { borderBottomColor: v("color-border") } } },
    MuiOutlinedInput: {
      styleOverrides: {
        root: { backgroundColor: v("color-surface") },
        notchedOutline: { borderColor: v("color-border-strong") },
      },
    },
    MuiSwitch: {
      styleOverrides: {
        track: { backgroundColor: v("color-border-strong"), opacity: 0.5 },
        thumb: { backgroundColor: v("color-text-muted") },
        switchBase: {
          "&.Mui-checked + .MuiSwitch-track": { backgroundColor: v("color-accent"), opacity: 0.5 },
          "&.Mui-checked .MuiSwitch-thumb": { backgroundColor: v("color-accent") },
        },
      },
    },
    MuiAlert: {
      styleOverrides: {
        root: {
          variants: [
            severity("error", "danger"),
            severity("warning", "warning"),
            severity("info", "info"),
            severity("success", "success"),
          ],
        },
      },
    },
  },
});
