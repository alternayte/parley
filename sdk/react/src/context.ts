import type { ParleyClient } from "@parley/client";
import { createContext, createElement, useContext, type ReactNode } from "react";

const Context = createContext<ParleyClient | null>(null);

/** Gives the hooks below it a client. */
export function ParleyProvider({ client, children }: { client: ParleyClient; children?: ReactNode }) {
  return createElement(Context.Provider, { value: client }, children);
}

/** The client of the nearest ParleyProvider. */
export function useParley(): ParleyClient {
  const c = useContext(Context);
  if (!c) throw new Error("useParley needs a <ParleyProvider client={...}> above it");
  return c;
}
