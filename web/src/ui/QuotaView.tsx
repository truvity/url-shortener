import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Chip from "@mui/material/Chip";
import Paper from "@mui/material/Paper";
import Table from "@mui/material/Table";
import TableBody from "@mui/material/TableBody";
import TableCell from "@mui/material/TableCell";
import TableContainer from "@mui/material/TableContainer";
import TableRow from "@mui/material/TableRow";
import TextField from "@mui/material/TextField";
import Typography from "@mui/material/Typography";
import { type FormEvent, useEffect, useState } from "react";
import { deleteQuota, getQuota, localToIsoUtc, type QuotaInfo, setQuota } from "./api.ts";

/** What the service accepts as a ceiling: an integer a JSON number carries exactly. */
const MAX_CEILING = Number.MAX_SAFE_INTEGER;

/** An ISO 8601 UTC instant as a person reads it, or a dash. */
function when(iso: string | null | undefined): string {
  return iso ? new Date(iso).toLocaleString() : "—";
}

/**
 * The customer's link limit: what is used, the ceiling and where it comes
 * from, and the form that changes it.
 *
 * Every call goes through this app's own server, which refuses all of it
 * unless the request came through the admin route. The page shows the
 * server's refusal as it is rather than guessing who the caller is.
 */
export function QuotaView(): React.JSX.Element {
  const [reload, setReload] = useState(0);
  const [quota, setQuotaState] = useState<QuotaInfo | null>(null);
  const [error, setError] = useState("");
  const [actionError, setActionError] = useState("");
  const [done, setDone] = useState("");
  const [ceiling, setCeiling] = useState("");
  const [validFrom, setValidFrom] = useState("");
  const [busy, setBusy] = useState(false);
  const refresh = (): void => setReload((r) => r + 1);

  // biome-ignore lint/correctness/useExhaustiveDependencies: reload is a trigger refresh() bumps to force a re-run; the effect body never reads it.
  useEffect(() => {
    const cancel = new AbortController();
    setError("");
    getQuota(undefined, cancel.signal)
      .then(setQuotaState)
      .catch((e: Error) => {
        if (e.name !== "AbortError") setError(String(e.message));
      });
    return () => cancel.abort();
  }, [reload]);

  const submit = async (event: FormEvent): Promise<void> => {
    event.preventDefault();
    if (quota === null) return;
    setActionError("");
    setDone("");
    const text = ceiling.trim();
    const value = Number(text);
    // The service's rule, checked here too so a typo answers at once.
    if (!/^\d+$/.test(text) || !Number.isSafeInteger(value) || value > MAX_CEILING) {
      setActionError(`The ceiling is a whole number from 0 to ${MAX_CEILING}.`);
      return;
    }
    const from = localToIsoUtc(validFrom);
    if (validFrom !== "" && from === undefined) {
      setActionError("The valid-from time is not a date and time.");
      return;
    }
    if (value === 0 && !window.confirm("A ceiling of 0 blocks all link creation. Set it?")) return;
    if (
      value < quota.used &&
      !window.confirm(
        `The new ceiling ${value} is below the approximate use so far (${quota.used}). New links are refused until the period resets. Set it?`,
      )
    ) {
      return;
    }
    setBusy(true);
    try {
      await setQuota(quota.meter, value, from);
      setDone(`The ceiling is set to ${value}.`);
      setCeiling("");
      setValidFrom("");
      refresh();
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  const reset = async (): Promise<void> => {
    if (quota === null) return;
    if (!window.confirm("Remove the stored limit and go back to the default ceiling?")) return;
    setActionError("");
    setDone("");
    setBusy(true);
    try {
      await deleteQuota(quota.meter);
      setDone("The stored limit is removed; the default applies.");
      refresh();
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  if (error) {
    return (
      <Alert
        severity="error"
        action={
          <Button color="inherit" onClick={refresh}>
            Retry
          </Button>
        }
      >
        {error}
      </Alert>
    );
  }
  if (quota === null) return <Typography color="text.secondary">Loading…</Typography>;

  const stored = quota.limit;
  const rows: [string, React.ReactNode][] = [
    ["Meter", quota.meter],
    ["Period", quota.period],
    [
      "Used (approximate)",
      <Chip
        key="u"
        label={quota.used}
        variant="outlined"
        title="A counter for admission, not for billing"
      />,
    ],
    ["Ceiling", quota.ceiling],
    ["Source", quota.source],
    ["Resets at", when(quota.resetsAt)],
  ];
  if (stored) {
    rows.push(["Limit updated at", when(stored.updatedAt)], ["Limit valid from", when(stored.validFrom)]);
  }

  return (
    <>
      <Typography variant="h6" component="h2" sx={{ mb: 1 }}>
        Link limit
      </Typography>
      <Alert severity={quota.mode === "admin" ? "warning" : "info"} sx={{ mb: 2 }}>
        Quota mode: <strong>{quota.mode}</strong>.
        {quota.mode === "admin"
          ? " In this mode nothing is counted and nothing is refused, so usage always shows 0. The ceiling you set takes effect when the mode is switched to on."
          : " Links are counted, and creation is refused at the ceiling."}
      </Alert>

      <TableContainer component={Paper} variant="outlined" sx={{ mb: 3 }}>
        <Table size="small">
          <TableBody>
            {rows.map(([label, value]) => (
              <TableRow key={label}>
                <TableCell component="th" scope="row" sx={{ width: 220 }}>
                  {label}
                </TableCell>
                <TableCell>{value}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </TableContainer>

      {actionError && (
        <Alert severity="error" sx={{ mb: 2 }} onClose={() => setActionError("")}>
          {actionError}
        </Alert>
      )}
      {done && (
        <Alert severity="success" sx={{ mb: 2 }} onClose={() => setDone("")}>
          {done}
        </Alert>
      )}

      <Paper variant="outlined" sx={{ p: 2 }}>
        <Typography variant="subtitle1" sx={{ mb: 1.5 }}>
          Set the ceiling
        </Typography>
        <Box
          component="form"
          onSubmit={submit}
          sx={{ display: "flex", gap: 1.5, flexWrap: "wrap", alignItems: "center" }}
        >
          <TextField
            label="Ceiling (links per period)"
            required
            value={ceiling}
            onChange={(e) => setCeiling(e.target.value)}
            slotProps={{ htmlInput: { inputMode: "numeric" } }}
            sx={{ width: 220 }}
          />
          <TextField
            label="Valid from (optional)"
            type="datetime-local"
            value={validFrom}
            onChange={(e) => setValidFrom(e.target.value)}
            slotProps={{ inputLabel: { shrink: true } }}
            helperText="Your local time; empty means now"
            sx={{ width: 260 }}
          />
          <Button type="submit" variant="contained" disabled={busy}>
            {busy ? "Working…" : "Set ceiling"}
          </Button>
          <Button color="error" onClick={reset} disabled={busy || stored === null}>
            Back to default
          </Button>
        </Box>
      </Paper>
    </>
  );
}
