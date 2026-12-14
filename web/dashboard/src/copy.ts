import en from "./copy/en.json";

export type CopyKey = keyof typeof en;

/** Returns the English text for a key. All dashboard strings live in copy/en.json. */
export function t(key: CopyKey): string {
  return en[key];
}

/** Returns the English text for a key with {name} placeholders filled. */
export function tf(key: CopyKey, vars: Record<string, string | number>): string {
  return en[key].replace(/\{(\w+)\}/g, (_, k: string) => String(vars[k] ?? ""));
}
