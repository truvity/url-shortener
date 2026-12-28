/** The frame every page sits in, and the header every page starts with. */
import Box from "@mui/material/Box";
import Link from "@mui/material/Link";
import Typography from "@mui/material/Typography";

const CONTENT = "main-content";

export function Frame({
  account,
  children,
}: {
  account: React.ReactNode;
  children: React.ReactNode;
}): React.JSX.Element {
  return (
    <>
      <Link
        href={`#${CONTENT}`}
        sx={{
          position: "absolute",
          left: 8,
          top: 8,
          px: 2,
          py: 1,
          bgcolor: "background.paper",
          borderRadius: 1,
          zIndex: 1,
          // Out of sight until it has the keyboard's focus.
          "&:not(:focus)": { clipPath: "inset(50%)", width: "1px", height: "1px", overflow: "hidden", p: 0 },
        }}
      >
        Skip to content
      </Link>
      <Box component="header" sx={{ bgcolor: "background.paper", borderBottom: 1, borderColor: "divider" }}>
        <Box
          sx={{
            maxWidth: "var(--ui-width-content)",
            minHeight: "var(--ui-height-bar)",
            mx: "auto",
            px: 2,
            py: 1,
            display: "flex",
            flexWrap: "wrap",
            alignItems: "center",
            justifyContent: "space-between",
            gap: 2,
          }}
        >
          <Typography component="p" sx={{ fontWeight: 600 }}>
            URL Shortener
          </Typography>
          {account}
        </Box>
      </Box>
      <Box
        component="main"
        id={CONTENT}
        tabIndex={-1}
        sx={{ maxWidth: "var(--ui-width-content)", mx: "auto", px: 2, py: 3 }}
      >
        {children}
      </Box>
    </>
  );
}

/** The title, one line saying what the page is for, and the way back up if there is one. */
export function PageHeader({
  title,
  help,
  parent,
}: {
  title: string;
  help: string;
  parent?: { href: string; name: string };
}): React.JSX.Element {
  return (
    <Box component="header" sx={{ mb: 3 }}>
      {parent && (
        <Link href={parent.href} variant="body2" sx={{ display: "inline-block", py: 0.5, mb: 1 }}>
          ← {parent.name}
        </Link>
      )}
      <Typography variant="h1">{title}</Typography>
      <Typography color="textSecondary" sx={{ mt: 0.5, maxWidth: "var(--ui-width-text)" }}>
        {help}
      </Typography>
    </Box>
  );
}
