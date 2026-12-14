import type { ChannelPolicy, ChannelState, ParleyClient } from "@parley/client";
import type { JSX } from "preact";
import { useState } from "preact/hooks";
import { errorText, useRuntime, useT } from "./hooks.ts";

/** The number of party colours in the theme (--pl-party-0 to --pl-party-7). */
const partyColours = 8;

/** The display label of a party, or the party name when the policy has no label for it. */
export function partyLabel(p: ChannelPolicy | undefined, party: string): string {
  return p?.parties?.find((x) => x.name === party)?.label ?? party;
}

/** The colour of a party: --pl-party-<name> when the host sets it, else a theme colour by the party's order. */
export function partyColour(p: ChannelPolicy | undefined, party: string): string {
  const i = Math.max(0, p?.parties?.findIndex((x) => x.name === party) ?? 0) % partyColours;
  return `var(--pl-party-${party.replace(/[^a-zA-Z0-9_-]/g, "")}, var(--pl-party-${i}))`;
}

/** Joins labels as the locale joins a list: "Editor and Reviewer". */
export function joinLabels(locale: string, labels: string[]): string {
  return new Intl.ListFormat(locale, { type: "conjunction" }).format(labels);
}

/** The labels of the parties of an audience. */
export function audienceText(p: ChannelPolicy | undefined, locale: string, parties: string[]): string {
  return joinLabels(
    locale,
    parties.map((x) => partyLabel(p, x)),
  );
}

/** A party label in the party's colour. Colour always sits beside the text. */
export function PartyTag({ policy, party, level }: { policy?: ChannelPolicy; party?: string; level?: string }): JSX.Element | null {
  const t = useT();
  if (!party) return null;
  const lvl = level === "alias" ? t("policy.level.alias") : level === "hidden" ? t("policy.level.hidden") : "";
  return (
    <span class="pl-ptag" style={{ "--pl-pc": partyColour(policy, party) }}>
      {partyLabel(policy, party)}
      {lvl && <span class="pl-lvl"> · {lvl}</span>}
    </span>
  );
}

/** The banner of a policy channel: how others see the viewer, the stage, and signing (§15.2). */
export function PolicyBanner({ client, st }: { client: ParleyClient; st: ChannelState }): JSX.Element | null {
  const t = useT();
  const { locale } = useRuntime();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const p = st.channel.policy;
  if (!p) return null;
  const below = (p.seen_as ?? []).filter((s) => s.level !== "full").map((s) => s.label);
  let text: string;
  if (p.signed) text = t("policy.signed");
  else if (below.length === 0) text = t("policy.allSee");
  else text = (p.alias ? t("policy.you", { alias: p.alias }) + " " : "") + t("policy.hiddenFrom", { parties: joinLabels(locale, below) });
  const sign = async () => {
    if (!window.confirm(t("policy.confirmSign"))) return;
    setBusy(true);
    setError("");
    try {
      await client.signChannel(st.cid);
    } catch (err) {
      setError(t("error.generic", { reason: errorText(err) }));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div class="pl-banner" role="note">
      <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
        <rect x="3" y="7" width="10" height="7" rx="1.5" />
        <path d="M5.5 7V5a2.5 2.5 0 0 1 5 0v2" />
      </svg>
      <span class="pl-banner-text">{text}</span>
      {p.can_sign && (
        <button type="button" class="pl-ghost pl-sign" disabled={busy} onClick={() => void sign()}>
          {t("policy.sign")}
        </button>
      )}
      <span class="pl-stage">{t("policy.stage", { stage: p.stage })}</span>
      {error && (
        <span class="pl-banner-error" role="alert">
          {error}
        </span>
      )}
    </div>
  );
}
