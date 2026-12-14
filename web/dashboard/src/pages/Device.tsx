import { useEffect, useState } from "react";
import { call, decideDeviceLogin, getDeviceLogin, type AccountOutBody, type DeviceRequestView } from "../api";
import { t } from "../copy";
import { ErrorText, useAction } from "../ui";

const scopes = ["read", "write", "admin", "records", "audit"] as const;

/** Approves or denies a `parley login` by the code that the CLI printed. */
export function DevicePage({ code, account }: { code: string; account: AccountOutBody }) {
  const [userCode, setUserCode] = useState(code);
  const [request, setRequest] = useState<DeviceRequestView | null>(null);
  const [done, setDone] = useState<"approved" | "denied" | null>(null);
  const adminApps = (account.apps ?? []).filter((a) => a.role === "app_admin");

  const find = useAction(async (c: string) => {
    setRequest(await call(getDeviceLogin({ path: { user_code: c } })));
  });
  useEffect(() => {
    if (code) void find.run(code);
  }, [code]);

  const decide = useAction(async (approve: boolean, form?: FormData) => {
    const app = form ? String(form.get("app") ?? "") : "";
    const chosen = form ? scopes.filter((s) => form.get("scope-" + s) === "on") : [];
    if (approve && chosen.length === 0) throw new Error(t("device.noScope"));
    await call(
      decideDeviceLogin({
        path: { user_code: request!.user_code },
        body: { approve, scopes: approve ? chosen : undefined, app_id: approve && app ? app : undefined },
      }),
    );
    setDone(approve ? "approved" : "denied");
  });

  if (done) {
    return (
      <section className="card">
        <h1>{t("device.title")}</h1>
        <p role="status">{done === "approved" ? t("device.approved") : t("device.denied")}</p>
      </section>
    );
  }
  if (!request || request.status !== "pending") {
    return (
      <section className="card">
        <h1>{t("device.title")}</h1>
        <p>{t("device.intro")}</p>
        {request && <p className="error">{t("device.notPending")}</p>}
        <form onSubmit={(e) => (e.preventDefault(), find.run(userCode))}>
          <label>
            {t("device.code")}
            <input value={userCode} onChange={(e) => setUserCode(e.target.value)} required autoFocus autoComplete="off" />
          </label>
          <button type="submit" disabled={find.busy}>
            {t("device.find")}
          </button>
          <ErrorText error={find.error} />
        </form>
      </section>
    );
  }
  return (
    <section className="card">
      <h1>{t("device.title")}</h1>
      <p>{t("device.ask").replace("{client}", request.client_name).replace("{code}", request.user_code)}</p>
      <form onSubmit={(e) => (e.preventDefault(), decide.run(true, new FormData(e.currentTarget)))}>
        <label>
          {t("device.app")}
          <select name="app" defaultValue={account.instance_admin ? "" : adminApps[0]?.id}>
            {account.instance_admin && <option value="">{t("device.instance")}</option>}
            {adminApps.map((a) => (
              <option key={a.id} value={a.id}>
                {a.name}
              </option>
            ))}
          </select>
        </label>
        <fieldset>
          <legend>{t("device.scopes")}</legend>
          {scopes.map((s) => (
            <label key={s}>
              <input type="checkbox" name={"scope-" + s} defaultChecked={s === "read" || s === "write"} /> {t(`device.scope.${s}` as const)}
            </label>
          ))}
        </fieldset>
        <p className="note">{t("device.note")}</p>
        <div className="actions">
          <button type="submit" disabled={decide.busy}>
            {t("device.approve")}
          </button>
          <button type="button" disabled={decide.busy} onClick={() => decide.run(false)}>
            {t("device.deny")}
          </button>
        </div>
        <ErrorText error={decide.error} />
      </form>
    </section>
  );
}
