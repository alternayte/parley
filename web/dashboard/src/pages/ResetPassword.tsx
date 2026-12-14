import { useState } from "react";
import { call, passwordReset } from "../api";
import { t } from "../copy";
import { navigate } from "../router";
import { ErrorText, useAction } from "../ui";

export function ResetPasswordPage({ token, onDone }: { token: string; onDone: () => Promise<void> }) {
  const [done, setDone] = useState(false);
  const submit = useAction(async (form: FormData) => {
    const password = String(form.get("password"));
    if (password !== String(form.get("confirm"))) throw new Error(t("setup.mismatch"));
    await call(passwordReset({ body: { token, password } }));
    setDone(true);
  });
  return (
    <main className="card">
      <h1>{t("reset.title")}</h1>
      {done ? (
        <>
          <p>{t("reset.done")}</p>
          <button type="button" onClick={async () => (navigate("/"), await onDone())}>
            {t("signIn.title")}
          </button>
        </>
      ) : (
        <form onSubmit={(e) => (e.preventDefault(), submit.run(new FormData(e.currentTarget)))}>
          <label>
            {t("setup.password")}
            <input name="password" type="password" required minLength={12} autoComplete="new-password" autoFocus />
          </label>
          <label>
            {t("setup.confirm")}
            <input name="confirm" type="password" required minLength={12} autoComplete="new-password" />
          </label>
          <button type="submit" disabled={submit.busy}>
            {t("reset.submit")}
          </button>
          <ErrorText error={submit.error} />
        </form>
      )}
    </main>
  );
}
