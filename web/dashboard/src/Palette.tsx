import { useEffect, useMemo, useRef, useState } from "react";
import type { AccountOutBody } from "./api";
import { t, type CopyKey } from "./copy";
import { navigate } from "./router";

interface Entry {
  to: string;
  label: string;
  group: string;
}

/** The pages that the account can open: the top pages, then each app and the sections that its role allows. */
function entries(account: AccountOutBody): Entry[] {
  const top = t("palette.groupPages");
  const out: Entry[] = [
    { to: "/", label: t("nav.apps"), group: top },
    { to: "/tokens", label: t("nav.tokens"), group: top },
    ...(account.instance_admin ? [{ to: "/instance", label: t("nav.instance"), group: top }] : []),
    { to: "/account", label: t("nav.account"), group: top },
  ];
  const apps = account.apps ?? [];
  const named = (name: string) => apps.filter((a) => a.name === name).length;
  for (const app of apps) {
    // Two apps can have the same name: then the start of the ID tells them apart.
    const name = named(app.name) > 1 ? `${app.name} (${app.id.slice(0, 8)})` : app.name;
    const admin = app.role === "app_admin";
    const moderator = admin || app.role === "app_moderator";
    const auditor = admin || app.role === "app_auditor";
    const sections: [string, CopyKey, boolean][] = [
      ["", "nav.overview", true],
      ["/policies", "nav.policies", true],
      ["/channels", "nav.channels", true],
      ["/moderation", "nav.moderation", moderator],
      ["/users", "nav.users", moderator],
      ["/audit", "nav.audit", auditor],
      ["/usage", "nav.usage", auditor],
      ["/webhooks", "nav.webhooks", admin],
      ["/hooks", "nav.hooks", admin],
      ["/notify", "nav.notify", admin],
    ];
    for (const [path, key, allowed] of sections) {
      if (allowed) out.push({ to: `/apps/${app.id}${path}`, label: `${name}: ${t(key)}`, group: name });
    }
  }
  return out;
}

/** The command palette: Ctrl+K or Cmd+K opens it, the arrow keys choose a page, Enter opens it, Escape closes it. */
export function Palette({ account }: { account: AccountOutBody }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const all = useMemo(() => entries(account), [account]);
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  const shown = all.filter((e) => words.every((w) => e.label.toLowerCase().includes(w)));
  useEffect(() => {
    document.getElementById(`palette-${active}`)?.scrollIntoView({ block: "nearest" });
  }, [active]);

  const open = () => {
    setQuery("");
    setActive(0);
    dialog.current?.showModal();
    input.current?.focus();
  };
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        if (dialog.current?.open) dialog.current.close();
        else open();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const go = (e: Entry | undefined) => {
    if (!e) return;
    dialog.current?.close();
    navigate(e.to);
    // The main region takes the focus, so the next Tab starts on the new page.
    requestAnimationFrame(() => document.querySelector<HTMLElement>("main")?.focus());
  };

  return (
    <>
      <button type="button" className="palette-open" onClick={open} aria-keyshortcuts="Control+K Meta+K">
        {t("palette.open")} <kbd>{t("palette.shortcut")}</kbd>
      </button>
      <dialog ref={dialog} className="palette" aria-labelledby="palette-title">
        <h2 id="palette-title" className="sr-only">
          {t("palette.title")}
        </h2>
        <input
          ref={input}
          role="combobox"
          aria-expanded="true"
          aria-controls="palette-list"
          aria-autocomplete="list"
          aria-activedescendant={shown[active] ? `palette-${active}` : undefined}
          aria-label={t("palette.label")}
          placeholder={t("palette.placeholder")}
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            setActive(0);
          }}
          onKeyDown={(e) => {
            if (e.key === "ArrowDown") {
              e.preventDefault();
              setActive((a) => Math.min(a + 1, shown.length - 1));
            } else if (e.key === "ArrowUp") {
              e.preventDefault();
              setActive((a) => Math.max(a - 1, 0));
            } else if (e.key === "Enter") {
              e.preventDefault();
              go(shown[active]);
            }
          }}
        />
        <ul id="palette-list" role="listbox" aria-label={t("palette.label")}>
          {shown.map((e, i) => (
            <li
              key={e.to}
              id={`palette-${i}`}
              role="option"
              aria-selected={i === active}
              onMouseDown={(ev) => ev.preventDefault()}
              onClick={() => go(e)}
            >
              {e.label}
            </li>
          ))}
        </ul>
        {shown.length === 0 && (
          <p role="status">
            {t("palette.empty")}
          </p>
        )}
      </dialog>
    </>
  );
}
