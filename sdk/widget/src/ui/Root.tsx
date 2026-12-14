import type { ComponentChildren, JSX } from "preact";
import { useRuntime, useT } from "./hooks.ts";

/** The themed box around every element. It also shows the setup state before Parley.init finishes. */
export function Root({ children, bare }: { children: ComponentChildren; bare?: boolean }): JSX.Element {
  const { theme, locale } = useRuntime();
  return (
    <div
      class={bare ? "pl-root pl-launcher" : "pl-root"}
      lang={locale}
      data-mode={theme.mode ?? "light"}
      data-density={theme.density ?? "comfortable"}
    >
      <div class="pl-container">{children}</div>
    </div>
  );
}

export function NotReady(): JSX.Element {
  const t = useT();
  const { error } = useRuntime();
  return (
    <p class={error ? "pl-alert" : "pl-note"} role={error ? "alert" : "status"}>
      {error ? t("error.generic", { reason: error }) : t("setup.missing")}
    </p>
  );
}
