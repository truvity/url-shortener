import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Link from "@mui/material/Link";
import Table from "@mui/material/Table";
import TableBody from "@mui/material/TableBody";
import TableCell from "@mui/material/TableCell";
import TableHead from "@mui/material/TableHead";
import TableRow from "@mui/material/TableRow";
import type { UrlInfo } from "./api.ts";
import { when } from "./format.ts";

/** On a narrow screen each row is a block of lines, so the page never scrolls sideways. */
const ROW = {
  display: { xs: "grid", sm: "table-row" },
  gridTemplateColumns: "1fr auto",
  borderBottom: { xs: "1px solid var(--ui-color-border)", sm: 0 },
  "&:last-of-type": { borderBottom: 0 },
} as const;

const CELL = { borderBottom: { xs: 0, sm: undefined }, py: { xs: 0.5, sm: 1 } } as const;

/** A column's name, said again beside the value once the headings are gone. */
function Named({ name }: { name: string }): React.JSX.Element {
  return (
    <Box component="span" sx={{ display: { sm: "none" }, color: "text.secondary" }}>
      {name}:{" "}
    </Box>
  );
}

export function LinkTable({
  rows,
  onRetire,
}: {
  rows: readonly UrlInfo[];
  onRetire: (key: string) => void;
}): React.JSX.Element {
  return (
    <Table size="small" sx={{ display: { xs: "block", sm: "table" }, tableLayout: "auto" }}>
      <TableHead sx={{ display: { xs: "none", sm: "table-header-group" } }}>
        <TableRow>
          <TableCell>Short</TableCell>
          <TableCell>Target</TableCell>
          <TableCell align="right">Clicks</TableCell>
          <TableCell>Created</TableCell>
          <TableCell>
            <Box component="span" sx={{ position: "absolute", clipPath: "inset(50%)" }}>
              Actions
            </Box>
          </TableCell>
        </TableRow>
      </TableHead>
      <TableBody sx={{ display: { xs: "block", sm: "table-row-group" } }}>
        {rows.map((u) => (
          <TableRow key={u.key} hover sx={ROW}>
            <TableCell sx={CELL}>
              <Link
                href={`/r/${u.key}`}
                sx={{ fontFamily: "var(--ui-font-mono)", display: "inline-block", py: 0.5 }}
              >
                /r/{u.key}
              </Link>
            </TableCell>
            <TableCell
              sx={{
                ...CELL,
                gridColumn: "1 / -1",
                gridRow: { xs: 2, sm: "auto" },
                color: "text.secondary",
                overflowWrap: "anywhere",
                width: { sm: "100%" },
              }}
            >
              {/* Wrapped rather than cut off, so the whole address can be read. */}
              {u.longUrl}
            </TableCell>
            <TableCell
              align="right"
              sx={{ ...CELL, fontVariantNumeric: "tabular-nums", textAlign: { xs: "left", sm: "right" } }}
            >
              <Named name="Clicks" />
              {u.clicks}
            </TableCell>
            <TableCell sx={{ ...CELL, gridColumn: { xs: "1 / -1", sm: "auto" }, whiteSpace: "nowrap" }}>
              <Named name="Created" />
              {when(u.createdAt)}
            </TableCell>
            <TableCell align="right" sx={{ ...CELL, gridColumn: 2, gridRow: { xs: 1, sm: "auto" } }}>
              <Button color="error" aria-label={`Retire /r/${u.key}`} onClick={() => onRetire(u.key)}>
                Retire
              </Button>
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
