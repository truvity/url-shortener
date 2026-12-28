import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import FormControlLabel from "@mui/material/FormControlLabel";
import Paper from "@mui/material/Paper";
import Switch from "@mui/material/Switch";
import TextField from "@mui/material/TextField";
import Typography from "@mui/material/Typography";
import { type FormEvent, useEffect, useMemo, useState } from "react";
import { createUrl, deleteUrl, listUrls, type UrlPage } from "./api.ts";
import { CreatedNotice } from "./CreatedNotice.tsx";
import { PageHeader } from "./Frame.tsx";
import { LinkTable } from "./LinkTable.tsx";
import { shortUrl, visibleRows } from "./links.ts";
import { Empty, Failed, Loading } from "./states.tsx";

/** Exactly what the service will accept, so the refusal arrives here. */
const KEY_SHAPE = /^[a-zA-Z0-9]{8}$/;

const KEY_RULE = "A custom key is exactly 8 letters or digits.";

/**
 * The shortener's whole surface: create, list with click counts, retire.
 *
 * It holds no database credential and no address for the service that owns
 * the table. Every line here goes through this app's own server, which is
 * the seam this example is about — a front end that asks rather than reads.
 */
export function UrlsView(): React.JSX.Element {
  const [reload, setReload] = useState(0);
  const [page, setPage] = useState<UrlPage | null>(null);
  const [createdKey, setCreatedKey] = useState("");
  const [showProbes, setShowProbes] = useState(false);
  const [error, setError] = useState("");
  const [actionError, setActionError] = useState("");
  const [keyError, setKeyError] = useState("");
  const [longUrl, setLongUrl] = useState("");
  const [customKey, setCustomKey] = useState("");
  const [busy, setBusy] = useState(false);
  const [filter, setFilter] = useState("");
  const refresh = (): void => setReload((r) => r + 1);

  // biome-ignore lint/correctness/useExhaustiveDependencies: reload is a trigger refresh() bumps to force a re-run; the effect body never reads it.
  useEffect(() => {
    // Aborted on unmount, so a slow answer to a question nobody is asking
    // any more does not set state on a component that is gone.
    const cancel = new AbortController();
    setError("");
    listUrls(cancel.signal, !showProbes)
      .then(setPage)
      .catch((e: Error) => {
        if (e.name !== "AbortError") setError(String(e.message));
      });
    return () => cancel.abort();
  }, [reload, showProbes]);

  const submit = async (event: FormEvent): Promise<void> => {
    event.preventDefault();
    setActionError("");
    setKeyError("");
    setCreatedKey("");
    const key = customKey.trim();
    // The service's rule, checked here too. Not instead of there — the
    // service still refuses — but so a typo answers immediately rather
    // than after a round trip.
    if (key && !KEY_SHAPE.test(key)) {
      setKeyError(KEY_RULE);
      return;
    }
    setBusy(true);
    try {
      const created = await createUrl(longUrl.trim(), key || undefined);
      setCreatedKey(created.key);
      setLongUrl("");
      setCustomKey("");
      refresh();
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  const remove = async (key: string): Promise<void> => {
    if (!window.confirm(`Retire /r/${key}? The short link stops working.`)) return;
    setActionError("");
    try {
      await deleteUrl(key);
      refresh();
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e));
    }
  };

  const rows = useMemo(() => visibleRows(page?.urls ?? [], filter, showProbes), [page, filter, showProbes]);

  // Shown over a failed listing too: the create it reports did happen.
  const created = createdKey && (
    <CreatedNotice
      key={createdKey}
      url={shortUrl(createdKey, window.location.origin)}
      onClose={() => setCreatedKey("")}
    />
  );

  const header = (
    <PageHeader title="Short links" help="Make a short link and see how often it is followed." />
  );

  if (error) {
    return (
      <>
        {header}
        {created}
        <Failed message={error} onRetry={refresh} />
      </>
    );
  }
  if (page === null) {
    return (
      <>
        {header}
        <Loading what="the links" />
      </>
    );
  }

  return (
    <>
      {header}
      <Paper variant="outlined" sx={{ p: 2, mb: 3 }}>
        <Box
          component="form"
          onSubmit={submit}
          sx={{ display: "flex", gap: 1.5, flexWrap: "wrap", alignItems: "flex-start" }}
        >
          <TextField
            label="Long URL"
            type="url"
            required
            value={longUrl}
            onChange={(e) => setLongUrl(e.target.value)}
            sx={{ flex: "1 1 16rem" }}
            placeholder="https://example.com"
          />
          <TextField
            label="Custom key"
            value={customKey}
            onChange={(e) => setCustomKey(e.target.value)}
            slotProps={{ htmlInput: { maxLength: 8 } }}
            error={keyError !== ""}
            helperText={keyError || "Optional: 8 letters or digits"}
            sx={{ flex: "1 1 12rem", maxWidth: { sm: "14rem" } }}
          />
          <Button type="submit" variant="contained" disabled={busy} sx={{ height: 56 }}>
            {busy ? "Shortening…" : "Shorten"}
          </Button>
        </Box>
      </Paper>

      {created}

      {actionError && (
        <Alert severity="error" sx={{ mb: 2 }} onClose={() => setActionError("")}>
          {actionError}
        </Alert>
      )}

      <Box sx={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 1.5, mb: 1.5 }}>
        <Typography variant="h2" sx={{ flex: "1 0 auto" }}>
          All links
        </Typography>
        <FormControlLabel
          label="Show probe and expired links"
          control={<Switch checked={showProbes} onChange={(e) => setShowProbes(e.target.checked)} />}
        />
        <TextField
          label="Filter links"
          size="small"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          sx={{ flex: "1 1 12rem", maxWidth: { sm: "16rem" } }}
        />
      </Box>

      <Paper variant="outlined">
        {rows.length > 0 ? (
          <LinkTable rows={rows} onRetire={remove} />
        ) : filter ? (
          <Empty title="Nothing matches">
            <Button onClick={() => setFilter("")}>Clear the filter</Button>
          </Empty>
        ) : (
          <Empty title="No short links yet">Paste a long address above to make the first one.</Empty>
        )}
      </Paper>
      {page.more && (
        <Typography variant="body2" color="textSecondary" sx={{ mt: 1 }}>
          Only the newest links are shown.
        </Typography>
      )}
    </>
  );
}
