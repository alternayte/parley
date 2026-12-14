import type { ParleyClient } from "@parley/client";
import type { JSX } from "preact";
import { useEffect, useState } from "preact/hooks";
import { useStore, useT } from "./hooks.ts";
import { Inbox } from "./Inbox.tsx";
import { Root } from "./Root.tsx";

export function Launcher({ client }: { client: ParleyClient }): JSX.Element {
  const t = useT();
  const snap = useStore(client);
  const [open, setOpen] = useState(false);
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open]);
  return (
    <>
      <button
        type="button"
        class="pl-launcher-btn"
        aria-expanded={open}
        aria-label={open ? t("launcher.close") : t("launcher.open")}
        onClick={() => setOpen(!open)}
      >
        <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
          <path d="M21 12a8 8 0 01-11.6 7.1L4 20l1-4.6A8 8 0 1121 12z" />
        </svg>
        {snap.totalUnread + snap.notifications.unseen > 0 && (
          <span class="pl-badge" aria-label={t("launcher.badge", { n: snap.totalUnread, m: snap.notifications.unseen })}>
            {snap.totalUnread + snap.notifications.unseen}
          </span>
        )}
      </button>
      {open && (
        <div class="pl-launcher-panel">
          <Root>
            <Inbox client={client} />
          </Root>
        </div>
      )}
    </>
  );
}
