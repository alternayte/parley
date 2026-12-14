import type { ParleyClient, StoreSnapshot } from "@parley/client";
import { useEffect, useState } from "preact/hooks";
import { translate, type Key } from "../i18n.ts";
import { current, subscribe } from "../runtime.ts";

/** Re-renders on every runtime change (init, locale, theme) and returns the runtime state. */
export function useRuntime() {
  const [, force] = useState(0);
  useEffect(() => subscribe(() => force((n) => n + 1)), []);
  return current();
}

/** Re-renders on every store change and returns the snapshot. */
export function useStore(client: ParleyClient): StoreSnapshot {
  const [, force] = useState(0);
  useEffect(() => client.store.subscribe(() => force((n) => n + 1)), [client]);
  return client.store.snapshot();
}

/** The connection state of the client. */
export function useConnection(client: ParleyClient): string {
  const [s, set] = useState(client.state);
  useEffect(() => client.onState(set), [client]);
  return s;
}

export type T = (key: Key, vars?: Record<string, string | number>) => string;

export function useT(): T {
  const { locale } = useRuntime();
  return (key, vars) => translate(locale, key, vars);
}

export function errorText(err: unknown): string {
  if (err && typeof err === "object" && "message" in err) return String((err as { message: unknown }).message);
  return String(err);
}
