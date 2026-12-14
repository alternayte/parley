import { useEffect, useState } from "react";
import {
  call,
  deleteInstanceEmailSettings,
  getDeadDeliveries,
  getInstanceEmailSettings,
  getInstanceSettings,
  getInstanceStatus,
  listApps,
  replayDeliveries,
  setInstanceEmailSettings,
  testInstanceEmailSettings,
  updateInstanceSettings,
  type AppView,
  type Diagnosis,
  type InstanceSettingsView,
} from "../api";
import { t, tf } from "../copy";
import { ErrorText, useAction } from "../ui";
import { EmailSettingsForm } from "./Notify";

/** Instance admin: diagnostics of every dependency (§17), instance settings, and dead deliveries with replay. */
export function InstancePage() {
  const [status, setStatus] = useState<Diagnosis | null>(null);
  const [settings, setSettings] = useState<InstanceSettingsView | null>(null);
  const [apps, setApps] = useState<AppView[]>([]);
  const [dead, setDead] = useState<number | null>(null);
  const [notice, setNotice] = useState("");

  const check = useAction(async () => {
    setStatus(await call(getInstanceStatus()));
  });
  const load = useAction(async () => {
    setSettings(await call(getInstanceSettings()));
    setApps((await call(listApps())).apps ?? []);
    setDead((await call(getDeadDeliveries())).dead);
  });
  useEffect(() => {
    void check.run();
    void load.run();
  }, []);

  const save = useAction(async (form: FormData) => {
    const list = (name: string) =>
      String(form.get(name))
        .split(/[\s,]+/)
        .map((s) => s.trim())
        .filter(Boolean);
    setSettings(
      await call(
        updateInstanceSettings({
          body: {
            bridges: { events: list("bridge_events") },
            ingest: { apps: apps.filter((a) => form.get("ingest." + a.id) === "on").map((a) => a.id) },
            delivery: { webhook_concurrency_per_app: Number(form.get("concurrency")) },
          },
        }),
      ),
    );
    setNotice(t("instance.saved"));
  });
  const replay = useAction(async () => {
    const r = await call(replayDeliveries({ body: {} }));
    setNotice(tf("instance.replayed", { n: r.moved }));
    setDead((await call(getDeadDeliveries())).dead);
  });

  return (
    <section>
      <h1>{t("instance.title")}</h1>
      {notice && (
        <p className="notice" role="status">
          {notice}
        </p>
      )}

      <h2>{t("instance.diagnostics")}</h2>
      <p className="sub">{t("instance.diagnosticsIntro")}</p>
      <ErrorText error={check.error} />
      {status && (
        <>
          <dl className="facts">
            <dt>{t("instance.version")}</dt>
            <dd>{status.version}</dd>
            <dt>{t("instance.migrations")}</dt>
            <dd>
              {status.migrations_applied}
              {(status.migrations_pending ?? []).length > 0 && (
                <span className="error"> {tf("instance.pending", { n: (status.migrations_pending ?? []).length })}</span>
              )}
            </dd>
            {status.queuebox_schema && (
              <>
                <dt>{t("instance.queueboxSchema")}</dt>
                <dd>{status.queuebox_schema}</dd>
              </>
            )}
            <dt>{t("instance.lag")}</dt>
            <dd>{tf("instance.seconds", { n: Math.round(status.dispatch_lag_seconds) })}</dd>
          </dl>
          <table>
            <thead>
              <tr>
                <th>{t("instance.check")}</th>
                <th>{t("instance.result")}</th>
                <th>{t("instance.reason")}</th>
              </tr>
            </thead>
            <tbody>
              {(status.checks ?? []).map((c) => (
                <tr key={c.name}>
                  <td>
                    <code>{c.name}</code>
                  </td>
                  <td>
                    <span className={c.pass ? "ok" : "error"}>{c.pass ? t("instance.pass") : t("instance.fail")}</span>
                  </td>
                  <td>{c.reason}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
      <button type="button" onClick={() => check.run()} disabled={check.busy}>
        {t("instance.runChecks")}
      </button>

      <h2>{t("instance.settings")}</h2>
      <ErrorText error={load.error} />
      {settings && (
        <form key={settings.revision} onSubmit={(e) => (e.preventDefault(), save.run(new FormData(e.currentTarget)))}>
          <label>
            {t("instance.bridgeEvents")}
            <input
              name="bridge_events"
              defaultValue={(settings.settings.bridges.events ?? []).join(", ")}
              placeholder="message.*, channel.*"
            />
          </label>
          <p className="note">{t("instance.bridgeNote")}</p>
          <fieldset>
            <legend>{t("instance.ingestApps")}</legend>
            {apps.map((a) => (
              <label key={a.id} className="check">
                <input type="checkbox" name={"ingest." + a.id} defaultChecked={(settings.settings.ingest.apps ?? []).includes(a.id)} />{" "}
                {a.name}
              </label>
            ))}
            <p className="note">{t("instance.ingestNote")}</p>
          </fieldset>
          <label>
            {t("instance.concurrency")}
            <input
              name="concurrency"
              type="number"
              min={1}
              max={32}
              defaultValue={settings.settings.delivery.webhook_concurrency_per_app}
            />
          </label>
          <button type="submit" disabled={save.busy}>
            {t("instance.save")}
          </button>
          <span className="note"> {tf("instance.revision", { n: settings.revision })}</span>
          <ErrorText error={save.error} />
        </form>
      )}

      <h2>{t("email.instanceTitle")}</h2>
      <p className="sub">{t("email.instanceIntro")}</p>
      <EmailSettingsForm
        load={() => call(getInstanceEmailSettings())}
        save={(body) => call(setInstanceEmailSettings({ body }))}
        test={(to) => call(testInstanceEmailSettings({ body: { to } }))}
        remove={() => call(deleteInstanceEmailSettings())}
      />

      <h2>{t("instance.dead")}</h2>
      <p className="sub">{t("instance.deadIntro")}</p>
      {dead !== null && <p>{tf("instance.deadCount", { n: dead })}</p>}
      <button type="button" onClick={() => replay.run()} disabled={replay.busy || !dead}>
        {t("instance.replay")}
      </button>
      <ErrorText error={replay.error} />
    </section>
  );
}
