import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Typography from "@mui/material/Typography";
import { useEffect, useState } from "react";

import { type AccountConfig, fetchPerson, type Person, readAccountConfig } from "./account.ts";

/** Read by a screen reader, not drawn. */
const SCREEN_READER_ONLY = {
  position: "absolute",
  width: "1px",
  height: "1px",
  overflow: "hidden",
  clipPath: "inset(50%)",
  whiteSpace: "nowrap",
} as const;

/** The name, the e-mail address and the way out, or nothing when nobody is known. */
export function AccountView({
  person,
  signOutPath,
}: {
  person: Person | undefined;
  signOutPath: string;
}): React.JSX.Element | null {
  if (person === undefined) return null;
  return (
    <Box
      component="nav"
      aria-label="Account"
      sx={{ display: "flex", alignItems: "center", gap: 1.5, minWidth: 0 }}
    >
      {person.label !== "" && (
        <Box sx={{ minWidth: 0, maxWidth: "16rem", textAlign: "right" }}>
          <Typography variant="body2" noWrap title={person.label}>
            <Box component="span" sx={SCREEN_READER_ONLY}>
              Signed in as{" "}
            </Box>
            {person.label}
          </Typography>
          {person.email !== "" && (
            <Typography variant="caption" component="p" color="text.secondary" noWrap title={person.email}>
              {person.email}
            </Typography>
          )}
        </Box>
      )}
      {/* A link, not a button: the sign-out page is what signs out. */}
      <Button href={signOutPath} variant="outlined" size="small" sx={{ flexShrink: 0 }}>
        Sign out
      </Button>
    </Box>
  );
}

/** The header's account corner: nothing at all unless the server configured it. */
export function Account(): React.JSX.Element | null {
  const [config] = useState<AccountConfig | undefined>(() => readAccountConfig());
  const [person, setPerson] = useState<Person>();

  useEffect(() => {
    if (config === undefined) return;
    const abort = new AbortController();
    void fetchPerson(config.whoamiPath, abort.signal).then((answer) => {
      if (!abort.signal.aborted) setPerson(answer);
    });
    return () => abort.abort();
  }, [config]);

  if (config === undefined) return null;
  return <AccountView person={person} signOutPath={config.signOutPath} />;
}
