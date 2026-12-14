import { useEffect, useState } from "react";
import {
  appHeaders,
  call,
  createWebhook,
  deleteWebhook,
  listWebhookDeliveries,
  listWebhooks,
  resendWebhookDelivery,
  testWebhook,
  updateWebhook,
  type AppView,
  type LogEntry,
  type TestResult,
  type WebhookView,
} from "../api";
import { t, tf } from "../copy";
import { CopyValue, ErrorText, useAction } from "../ui";

/** Webhooks of an app: create, test, pause and resume, and the deliveries log with resend (§12.1, §15.4). */
export function WebhooksPage({ app }: { app: AppView }) {
  const headers = appHeaders(app.api_key);
  const [hooks, setHooks] = useState<WebhookView[] | null>(null);
  const [created, setCreated] = useState<WebhookView | null>(null);
  const [selected, setSelected] = useState<string>();
  const [tests, setTests] = useState<Record<string, TestResult>>({});

  const load = useAction(async () => {
    setHooks((await call(listWebhooks({ headers }))).webhooks ?? []);
  });
  useEffect(() => {
    void load.run();
  }, [app.id]);

  const create = useAction(async (el: HTMLFormElement) => {
    const form = new FormData(el);
    const events = String(form.get("events"))
      .split(/[\s,]+/)
      .map((s) => s.trim())
      .filter(Boolean);
    const w = await call(
      createWebhook({
        headers,
        body: { url: String(form.get("url")).trim(), events, disclosure: form.get("disclosure") === "handles" ? "handles" : "full" },
      }),
    );
    setCreated(w);
    el.reset();
    await load.run();
  });
  const test = useAction(async (id: string) => {
    const r = await call(testWebhook({ headers, path: { webhook_id: id } }));
    setTests((cur) => ({ ...cur, [id]: r }));
  });
  const setStatus = useAction(async (id: string, status: "active" | "paused") => {
    await call(updateWebhook({ headers, path: { webhook_id: id }, body: { status } }));
    await load.run();
  });
  const remove = useAction(async (id: string) => {
    await call(deleteWebhook({ headers, path: { webhook_id: id } }));
    if (selected === id) setSelected(undefined);
    await load.run();
  });

  return (
    <section>
      <h1>{t("webhooks.title")}</h1>
      <p className="sub">{t("webhooks.intro")}</p>
      <ErrorText error={load.error ?? test.error ?? setStatus.error ?? remove.error} />
      {hooks === null ? (
        <p>{t("common.loading")}</p>
      ) : hooks.length === 0 ? (
        <p className="note">{t("webhooks.empty")}</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>{t("webhooks.url")}</th>
              <th>{t("webhooks.events")}</th>
              <th>{t("webhooks.disclosure")}</th>
              <th>{t("webhooks.status")}</th>
              <th>
                <span className="sr">{t("channels.actions")}</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {hooks.map((w) => (
              <tr key={w.id} aria-selected={selected === w.id}>
                <td>
                  <code>{w.url}</code>
                  <div className="note">…{w.secret_last4}</div>
                </td>
                <td>{(w.events ?? []).length ? (w.events ?? []).join(", ") : t("webhooks.allEvents")}</td>
                <td>{w.disclosure}</td>
                <td>
                  <span className={w.status === "active" ? "ok" : "error"}>{w.status}</span>
                  {w.status === "paused" && <div className="note">{t("webhooks.pausedNote")}</div>}
                  {w.consecutive_failures > 0 && <div className="note">{tf("webhooks.failures", { n: w.consecutive_failures })}</div>}
                  {tests[w.id] && <TestLine result={tests[w.id]} />}
                </td>
                <td>
                  <div className="actions">
                    <button type="button" onClick={() => setSelected(w.id)}>
                      {t("webhooks.deliveries")}
                    </button>
                    <button type="button" onClick={() => test.run(w.id)} disabled={test.busy}>
                      {t("webhooks.test")}
                    </button>
                    {w.status === "active" ? (
                      <button type="button" onClick={() => setStatus.run(w.id, "paused")} disabled={setStatus.busy}>
                        {t("webhooks.pause")}
                      </button>
                    ) : (
                      <button type="button" onClick={() => setStatus.run(w.id, "active")} disabled={setStatus.busy}>
                        {t("webhooks.resume")}
                      </button>
                    )}
                    <button type="button" onClick={() => remove.run(w.id)} disabled={remove.busy}>
                      {t("webhooks.delete")}
                    </button>
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}

      <h2>{t("webhooks.create")}</h2>
      {created?.secret && (
        <div className="notice">
          <p>{t("webhooks.created")}</p>
          <CopyValue label={t("webhooks.secret")} value={created.secret} />
        </div>
      )}
      <form onSubmit={(e) => (e.preventDefault(), create.run(e.currentTarget))}>
        <div className="fields">
          <label>
            {t("webhooks.url")}
            <input name="url" type="url" required placeholder="https://hooks.example.com/parley" />
          </label>
          <label>
            {t("webhooks.events")}
            <input name="events" placeholder="message.new, member.*" />
          </label>
          <label>
            {t("webhooks.disclosure")}
            <select name="disclosure" defaultValue="full">
              <option value="full">{t("webhooks.disclosure.full")}</option>
              <option value="handles">{t("webhooks.disclosure.handles")}</option>
            </select>
          </label>
        </div>
        <p className="note">{t("webhooks.eventsNote")}</p>
        <button type="submit" disabled={create.busy}>
          {t("webhooks.create")}
        </button>
        <ErrorText error={create.error} />
      </form>

      {selected && <DeliveriesLog app={app} webhookId={selected} />}
    </section>
  );
}

function TestLine({ result }: { result: TestResult }) {
  if (result.ok) return <div className="ok">{tf("webhooks.testOk", { status: result.http_status ?? "" })}</div>;
  return (
    <div className="error" role="alert">
      {result.error}
      {result.next_action && <div className="note">{result.next_action}</div>}
    </div>
  );
}

/** The delivery attempts of one webhook of the last 14 days, newest first, with resend. */
function DeliveriesLog({ app, webhookId }: { app: AppView; webhookId: string }) {
  const headers = appHeaders(app.api_key);
  const [rows, setRows] = useState<LogEntry[] | null>(null);
  const [failedOnly, setFailedOnly] = useState(false);
  const [resent, setResent] = useState<string>();
  const load = useAction(async () => {
    const q = failedOnly ? { status: "failed" as const } : undefined;
    setRows((await call(listWebhookDeliveries({ headers, path: { webhook_id: webhookId }, query: q }))).deliveries ?? []);
  });
  useEffect(() => {
    void load.run();
  }, [webhookId, failedOnly]);
  const resend = useAction(async (deliveryId: string) => {
    await call(resendWebhookDelivery({ headers, path: { webhook_id: webhookId, delivery_id: deliveryId } }));
    setResent(deliveryId);
    await load.run();
  });

  return (
    <>
      <h2>{t("webhooks.log")}</h2>
      <div className="actions">
        <label className="check">
          <input type="checkbox" checked={failedOnly} onChange={(e) => setFailedOnly(e.currentTarget.checked)} /> {t("webhooks.failedOnly")}
        </label>
        <button type="button" onClick={() => load.run()} disabled={load.busy}>
          {t("webhooks.refresh")}
        </button>
      </div>
      {resent && (
        <p className="notice" role="status">
          {tf("webhooks.resent", { id: resent })}
        </p>
      )}
      <ErrorText error={load.error ?? resend.error} />
      {rows === null ? (
        <p>{t("common.loading")}</p>
      ) : rows.length === 0 ? (
        <p className="note">{t("webhooks.logEmpty")}</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>{t("webhooks.at")}</th>
              <th>{t("webhooks.status")}</th>
              <th>{t("webhooks.attempt")}</th>
              <th>{t("webhooks.result")}</th>
              <th>
                <span className="sr">{t("channels.actions")}</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.id}>
                <td>{new Date(r.at).toLocaleString()}</td>
                <td>
                  <span className={r.status === "delivered" ? "ok" : "error"}>{r.status}</span>
                </td>
                <td>{r.attempt}</td>
                <td>
                  {r.http_status ? `HTTP ${r.http_status} ` : ""}
                  {r.error}
                  <div className="note">
                    <code>{r.delivery_id}</code>
                  </div>
                </td>
                <td>
                  {r.status !== "delivered" && (
                    <button type="button" onClick={() => resend.run(r.delivery_id)} disabled={resend.busy}>
                      {t("webhooks.resend")}
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}
