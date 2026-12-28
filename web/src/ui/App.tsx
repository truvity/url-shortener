import CssBaseline from "@mui/material/CssBaseline";
import { ThemeProvider } from "@mui/material/styles";
import { useEffect } from "react";
import { Account } from "./Account.tsx";
import { Frame } from "./Frame.tsx";
import { QuotaView } from "./QuotaView.tsx";
import { theme } from "./theme/theme.ts";
import { UrlsView } from "./UrlsView.tsx";

/** The one admin page. The server serves it only to a request its guard admits. */
const ADMIN_QUOTA_PATH = "/admin/quota";

/**
 * The shell: the frame, who is signed in (when told), and the view.
 *
 * There is deliberately no sign-in here. Whether this page is reached
 * through something that authenticates is the PLATFORM's decision, made at
 * the route in front of it, and the page shows nothing about it unless the
 * install says where to ask: with `account` configured the header shows the
 * name that endpoint answers and a link to its sign-out page (Account.tsx),
 * for display only. Without it, the default, an install with no gateway in
 * front serves the same page to whoever asks.
 *
 * Two views, so a switch on the path rather than a router. `/admin/quota`
 * is the customer's link limit; anything else is the links. The main page
 * does not link to it: it is customer-facing, and the admin page is for
 * whoever is sent its address. Whether a request may SEE it is the
 * server's decision (it serves the page only to a request its admin guard
 * admits), and the calls it makes are guarded again.
 */
export function App(): React.JSX.Element {
  const admin = window.location.pathname === ADMIN_QUOTA_PATH;
  useEffect(() => {
    document.title = `${admin ? "Link limit" : "Short links"} · URL Shortener`;
  }, [admin]);
  return (
    <ThemeProvider theme={theme}>
      {/* Normalises the browser's defaults, so the page looks the same
          whatever is rendering it. */}
      <CssBaseline />
      <Frame account={<Account />}>{admin ? <QuotaView /> : <UrlsView />}</Frame>
    </ThemeProvider>
  );
}
