import QRCode from "qrcode";
import { useEffect, useState } from "react";
import { call, getAccount, totpConfirm, totpDisable, totpEnrol, type TotpEnrolResponse } from "../api";
import { t } from "../copy";
import { ErrorText, useAction } from "../ui";

export function AccountPage() {
  const [email, setEmail] = useState("");
  const [totpOn, setTotpOn] = useState<boolean | null>(null);
  const [enrol, setEnrol] = useState<(TotpEnrolResponse & { qr: string }) | null>(null);
  const [codes, setCodes] = useState<string[] | null>(null);

  const load = async () => {
    const a = await call(getAccount());
    setEmail(a.email);
    setTotpOn(a.totp_enabled);
  };
  useEffect(() => {
    void load();
  }, []);

  const start = useAction(async () => {
    const out = await call(totpEnrol({ body: {} }));
    setEnrol({ ...out, qr: await QRCode.toDataURL(out.uri, { margin: 1, width: 192 }) });
  });
  const confirm = useAction(async (form: FormData) => {
    const out = await call(totpConfirm({ body: { code: String(form.get("code")).trim() } }));
    setCodes(out.recoveryCodes);
    setEnrol(null);
    setTotpOn(true);
  });
  const disable = useAction(async (form: FormData) => {
    await call(totpDisable({ body: { code: String(form.get("code")).trim() } }));
    setTotpOn(false);
    setCodes(null);
  });

  return (
    <section>
      <h1>{t("account.title")}</h1>
      <p>{email}</p>
      <h2>{t("account.totp")}</h2>
      {codes && (
        <div className="notice">
          <p>{t("account.codes")}</p>
          <ul className="codes">
            {codes.map((c) => (
              <li key={c}>
                <code>{c}</code>
              </li>
            ))}
          </ul>
        </div>
      )}
      {totpOn ? (
        <>
          <p>{t("account.totpOn")}</p>
          <form className="row" onSubmit={(e) => (e.preventDefault(), disable.run(new FormData(e.currentTarget)))}>
            <label>
              {t("account.disableCode")}
              <input name="code" required inputMode="numeric" autoComplete="one-time-code" />
            </label>
            <button type="submit" disabled={disable.busy}>
              {t("account.disable")}
            </button>
          </form>
          <ErrorText error={disable.error} />
        </>
      ) : enrol ? (
        <>
          <p>{t("account.scan")}</p>
          <img src={enrol.qr} alt="" width={192} height={192} />
          <p>
            {t("account.secret")}: <code data-testid="totp-secret">{enrol.secret}</code>
          </p>
          <form className="row" onSubmit={(e) => (e.preventDefault(), confirm.run(new FormData(e.currentTarget)))}>
            <label>
              {t("signIn.code")}
              <input name="code" required inputMode="numeric" autoComplete="one-time-code" autoFocus />
            </label>
            <button type="submit" disabled={confirm.busy}>
              {t("account.confirm")}
            </button>
          </form>
          <ErrorText error={confirm.error} />
        </>
      ) : (
        <>
          {totpOn === false && <p>{t("account.totpOff")}</p>}
          <button type="button" onClick={() => start.run()} disabled={start.busy}>
            {t("account.enrol")}
          </button>
          <ErrorText error={start.error} />
        </>
      )}
    </section>
  );
}
