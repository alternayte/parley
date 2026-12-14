import en from "./copy/en.json";

export type CopyKey = keyof typeof en;

/** Returns the English text for a key. All dashboard strings live in copy/en.json. */
export function t(key: CopyKey): string {
  return en[key];
}
