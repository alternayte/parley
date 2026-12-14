import { ParleyClient } from "@parley/client";
import { pickLocale } from "./i18n.ts";

/** Theme settings. Each colour or size maps to a CSS variable that a host may also set directly (--pl-*). */
export interface Theme {
  mode?: "light" | "dark" | "auto";
  accent?: string;
  accentInk?: string;
  radius?: string;
  font?: string;
  density?: "comfortable" | "compact";
  /** Any other --pl-* variable, without the prefix: { surface: "#fff" } sets --pl-surface. */
  vars?: Record<string, string>;
}

export interface InitOptions {
  apiKey: string;
  baseUrl: string;
  /** Returns a user token from the host's backend. Called again when the token expires. */
  tokenProvider: () => Promise<string>;
  /** "en" or "fr"; defaults to the browser language. */
  locale?: string;
  theme?: Theme;
  /** An existing client to share with the host app; apiKey, baseUrl and tokenProvider are then ignored. */
  client?: ParleyClient;
}

export interface State {
  client?: ParleyClient;
  locale: string;
  theme: Theme;
  error?: string;
}

const state: State = { locale: pickLocale(typeof navigator === "undefined" ? undefined : navigator.language), theme: {} };
const listeners = new Set<() => void>();

function emit(): void {
  for (const fn of listeners) fn();
}

export function subscribe(fn: () => void): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

export function current(): Readonly<State> {
  return state;
}

/** Creates the client, connects it and renders every Parley element on the page. */
export async function init(o: InitOptions): Promise<ParleyClient> {
  if (o.locale) state.locale = pickLocale(o.locale);
  if (o.theme) applyTheme(o.theme);
  state.client?.disconnect();
  const client =
    o.client ??
    new ParleyClient({
      apiKey: o.apiKey,
      baseUrl: o.baseUrl,
      tokenProvider: o.tokenProvider,
      onError: (err) => console.warn("parley:", err),
    });
  state.client = client;
  state.error = undefined;
  emit();
  try {
    if (client.state === "idle" || client.state === "closed") await client.connect();
  } catch (err) {
    state.error = err instanceof Error ? err.message : String(err);
    emit();
    throw err;
  }
  emit();
  return client;
}

export function setLocale(locale: string): void {
  state.locale = pickLocale(locale);
  emit();
}

export function setTheme(theme: Theme): void {
  applyTheme(theme);
  emit();
}

const elementSelector = "parley-inbox, parley-channel, parley-launcher";

function applyTheme(theme: Theme): void {
  state.theme = { ...state.theme, ...theme, vars: { ...state.theme.vars, ...theme.vars } };
  const t = state.theme;
  const vars: Record<string, string | undefined> = {
    accent: t.accent,
    "accent-ink": t.accentInk,
    radius: t.radius,
    font: t.font,
    ...t.vars,
  };
  const decl = Object.entries(vars)
    .filter((e): e is [string, string] => typeof e[1] === "string" && /^[a-z0-9-]+$/.test(e[0]) && !/[;{}<]/.test(e[1]))
    .map(([k, v]) => `--pl-${k}:${v};`)
    .join("");
  let el = document.getElementById("parley-theme");
  if (!el) {
    el = document.createElement("style");
    el.id = "parley-theme";
    document.head.append(el);
  }
  el.textContent = decl ? `${elementSelector}{${decl}}` : "";
}
