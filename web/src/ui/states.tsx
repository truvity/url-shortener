/** What a view says while it waits, and when what it asked for did not arrive. */
import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import CircularProgress from "@mui/material/CircularProgress";
import Typography from "@mui/material/Typography";

export function Loading({ what }: { what: string }): React.JSX.Element {
  return (
    <Box role="status" sx={{ display: "flex", alignItems: "center", gap: 1.5, py: 4 }}>
      <CircularProgress size={20} aria-hidden="true" />
      <Typography color="textSecondary">Loading {what}…</Typography>
    </Box>
  );
}

export function Failed({ message, onRetry }: { message: string; onRetry: () => void }): React.JSX.Element {
  return (
    <Alert
      severity="error"
      action={
        <Button color="inherit" onClick={onRetry}>
          Try again
        </Button>
      }
    >
      {message}
    </Alert>
  );
}

/** Nothing to show: what would be here, and what to do about it. */
export function Empty({ title, children }: { title: string; children: React.ReactNode }): React.JSX.Element {
  return (
    <Box sx={{ py: 4, textAlign: "center" }}>
      <Typography sx={{ fontWeight: 600, mb: 0.5 }}>{title}</Typography>
      <Typography component="div" variant="body2" color="textSecondary">
        {children}
      </Typography>
    </Box>
  );
}
