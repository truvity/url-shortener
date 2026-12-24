import Alert from "@mui/material/Alert";
import Button from "@mui/material/Button";
import Link from "@mui/material/Link";
import { useState } from "react";

/** Says which short link a create made, until dismissed or the next create. */
export function CreatedNotice({ url, onClose }: { url: string; onClose: () => void }): React.JSX.Element {
  const [copied, setCopied] = useState<"no" | "yes" | "failed">("no");

  const copy = async (): Promise<void> => {
    try {
      await navigator.clipboard.writeText(url);
      setCopied("yes");
    } catch {
      // No clipboard on an insecure origin, or the browser refused.
      setCopied("failed");
    }
  };

  return (
    <Alert
      severity="success"
      sx={{ mb: 2 }}
      action={
        <>
          <Button color="inherit" onClick={copy}>
            {copied === "yes" ? "Copied" : "Copy"}
          </Button>
          <Button color="inherit" onClick={onClose}>
            Dismiss
          </Button>
        </>
      }
    >
      Your short link is ready:{" "}
      <Link href={url} sx={{ fontFamily: "monospace" }}>
        {url}
      </Link>
      {copied === "failed" && " (could not copy: select the link and copy it)"}
    </Alert>
  );
}
