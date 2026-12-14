import { useState } from "react";
import { call, signInEmail, totpRecovery, totpVerify } from "../api";
import { t } from "../copy";
import { ErrorText, useAction } from "../ui";

export function SignInPage({ onSignedIn }: { onSignedIn: () => Promise<void> }) {
  const [mfaToken, setMfaToken] = useState<string | null>(null);
  const [recovery, setRecovery] = useState(false);
  const [codeRejected, setCodeRejected] = useState(false);
  const signIn = useAction(async (form: FormData) => {
    setCodeRejected(false);
    const out = await call(signInEmail({ body: { email: String(form.get("email")), password: String(form.get("password")) } }));
    if (out.mfaRequired && out.mfaToken) {
      setMfaToken(out.mfaToken);
      return;
    }
    await onSignedIn();
  });
  const verify = useAction(async (form: FormData) => {
    const code = String(form.get("code")).trim();
    try {
      if (recovery) await call(totpRecovery({ body: { code, mfaToken: mfaToken! } }));
      else await call(totpVerify({ body: { code, mfaToken: mfaToken! } }));
    } catch {
      // The server uses up the challenge on a wrong code, so the next try starts with the password again.
      setMfaToken(null);
      setRecovery(false);
      setCodeRejected(true);
      return;
    }
    await onSignedIn();
  });

  if (mfaToken) {
    return (
      <main className="card">
        <h1>{t("signIn.title")}</h1>
        <form onSubmit={(e) => (e.preventDefault(), verify.run(new FormData(e.currentTarget)))}>
          <label>
            {recovery ? t("signIn.recovery") : t("signIn.code")}
            <input name="code" required autoFocus autoComplete="one-time-code" inputMode={recovery ? "text" : "numeric"} />
          </label>
          {recovery && <p className="note">{t("signIn.recoveryNote")}</p>}
          <button type="submit" disabled={verify.busy}>
            {t("signIn.verify")}
          </button>
          {!recovery && (
            <button type="button" className="link" onClick={() => setRecovery(true)}>
              {t("signIn.useRecovery")}
            </button>
          )}
          <ErrorText error={verify.error} />
        </form>
      </main>
    );
  }
  return (
    <main className="card">
      <h1>{t("signIn.title")}</h1>
      <form onSubmit={(e) => (e.preventDefault(), signIn.run(new FormData(e.currentTarget)))}>
        <label>
          {t("signIn.email")}
          <input name="email" type="email" required autoFocus autoComplete="username" />
        </label>
        <label>
          {t("signIn.password")}
          <input name="password" type="password" required autoComplete="current-password" />
        </label>
        <button type="submit" disabled={signIn.busy}>
          {t("signIn.submit")}
        </button>
        {codeRejected && (
          <p className="error" role="alert">
            {t("signIn.codeRejected")}
          </p>
        )}
        <ErrorText error={signIn.error} />
      </form>
    </main>
  );
}
