import type { JSX } from "preact";

const urlPattern = /https?:\/\/[^\s<>"'`]+/g;

/**
 * Renders message text as text nodes. Only http and https URLs become links; any other scheme stays text, and no
 * markup in the text is ever parsed (SI-14).
 */
export function MessageText({ text }: { text: string }): JSX.Element {
  const parts: (string | JSX.Element)[] = [];
  let last = 0;
  for (const m of text.matchAll(urlPattern)) {
    let url = m[0];
    const trimmed = url.replace(/[.,;:!?)\]}*_~]+$/, "");
    url = trimmed;
    const at = m.index ?? 0;
    if (at > last) parts.push(text.slice(last, at));
    parts.push(
      <a key={at} href={url} target="_blank" rel="noopener noreferrer nofollow ugc">
        {url}
      </a>,
    );
    last = at + url.length;
  }
  if (last < text.length) parts.push(text.slice(last));
  return <div class="pl-m-text">{parts}</div>;
}

export function initials(name: string): string {
  const words = name.trim().split(/\s+/).filter(Boolean);
  const s = words.length > 1 ? (words[0]?.[0] ?? "") + (words[1]?.[0] ?? "") : name.slice(0, 2);
  return s.toUpperCase() || "?";
}

/**
 * The avatar of a participant. Its shape says the disclosure level: a circle for a real person, a rounded square for
 * an alias, a dashed circle for a hidden participant. Alias and hidden avatars never load an image. In a policy
 * channel no avatar loads a remote image (§9.6): `remote` is false there.
 */
export function Avatar({
  name,
  image,
  level,
  remote = true,
}: {
  name: string;
  image?: string;
  level?: string;
  remote?: boolean;
}): JSX.Element {
  if (level === "hidden") {
    return (
      <span class="pl-av pl-av-hidden" aria-hidden="true">
        ?
      </span>
    );
  }
  if (level === "alias") {
    return (
      <span class="pl-av pl-av-alias" aria-hidden="true">
        {initials(name)}
      </span>
    );
  }
  return (
    <span class="pl-av" aria-hidden="true">
      {remote && image && /^https:\/\//.test(image) ? (
        <img src={image} alt="" loading="lazy" referrerPolicy="no-referrer" />
      ) : (
        initials(name)
      )}
    </span>
  );
}

export function formatSize(n: number, locale: string): string {
  const units = ["B", "KB", "MB", "GB"];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${new Intl.NumberFormat(locale, { maximumFractionDigits: i ? 1 : 0 }).format(v)} ${units[i]}`;
}

export function formatTime(iso: string, locale: string): string {
  const d = new Date(iso);
  const today = new Date();
  const sameDay = d.toDateString() === today.toDateString();
  return new Intl.DateTimeFormat(locale, sameDay ? { hour: "2-digit", minute: "2-digit" } : { day: "numeric", month: "short" }).format(d);
}
