import { client } from "./api/client.gen";

client.setConfig({ baseUrl: window.location.origin, credentials: "include" });

export * from "./api/sdk.gen";
export type * from "./api/types.gen";

type Result<T> = { data?: T; error?: unknown; response?: Response };

/** An API error with the server's message: a problem detail (Parley) or an error message (sign-in routes). */
export class ApiError extends Error {
  readonly status: number;
  readonly code?: string;
  /** The fields that the server names in the problem, with their messages. */
  readonly errors: { location?: string; message?: string }[];
  constructor(status: number, message: string, code?: string, errors: { location?: string; message?: string }[] = []) {
    super(message);
    this.status = status;
    this.code = code;
    this.errors = errors;
  }
}

/** The headers that name the app for a dashboard call to an app route. */
export function appHeaders(apiKey: string): Record<string, string> {
  return { "Parley-Api-Key": apiKey };
}

/** Awaits a generated SDK call and returns the data, or throws an ApiError. */
export async function call<T>(p: Promise<Result<T>>): Promise<T> {
  const r = await p;
  if (r.error !== undefined || !r.response?.ok) {
    const e = r.error as
      | {
          detail?: string;
          title?: string;
          code?: string;
          errors?: { location?: string; message?: string }[] | null;
          error?: { code: string; message: string };
        }
      | undefined;
    const msg = e?.detail ?? e?.error?.message ?? e?.title ?? `Request failed with status ${r.response?.status ?? "unknown"}.`;
    throw new ApiError(r.response?.status ?? 0, msg, e?.code ?? e?.error?.code, e?.errors ?? []);
  }
  return r.data as T;
}
