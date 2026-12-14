import en from "../locales/en.json";
import fr from "../locales/fr.json";

export type Key = keyof typeof en;
const locales: Record<string, Record<Key, string>> = { en, fr };

/** The locales of v1. */
export const supportedLocales = Object.keys(locales);

/** Picks a supported locale: the exact tag, then its language, then English. */
export function pickLocale(tag: string | undefined): string {
  if (!tag) return "en";
  const lower = tag.toLowerCase();
  if (locales[lower]) return lower;
  const lang = lower.split("-")[0] ?? "";
  return locales[lang] ? lang : "en";
}

/** Translates a key and fills {name} placeholders. */
export function translate(locale: string, key: Key, vars: Record<string, string | number> = {}): string {
  const s = (locales[locale] ?? en)[key] ?? en[key];
  return s.replace(/\{(\w+)\}/g, (_, k: string) => String(vars[k] ?? ""));
}
