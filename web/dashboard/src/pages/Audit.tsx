import { useEffect, useState } from "react";
import { appHeaders, call, listAuditLog, type AppView, type AuditRow } from "../api";
import { t } from "../copy";
import { ErrorText, useAction } from "../ui";

/** The audit log of an app, newest first, with filters (REQ-CORE-008, §15.4). */
export function AuditPage({ app }: { app: AppView }) {
  const headers = appHeaders(app.api_key);
  const [rows, setRows] = useState<AuditRow[] | null>(null);
  const [next, setNext] = useState<number | undefined>();
  const [filter, setFilter] = useState({ action: "", actor: "", target: "" });

  const load = useAction(async (before?: number) => {
    const query = {
      action: filter.action || undefined,
      actor: filter.actor || undefined,
      target: filter.target || undefined,
      before,
    };
    const page = await call(listAuditLog({ headers, query }));
    setRows((cur) => (before ? [...(cur ?? []), ...(page.rows ?? [])] : (page.rows ?? [])));
    setNext(page.next || undefined);
  });
  useEffect(() => {
    void load.run();
  }, [app.id]);

  return (
    <section>
      <h1>{t("audit.title")}</h1>
      <p className="sub">{t("audit.intro")}</p>
      <form
        className="row"
        role="search"
        onSubmit={(e) => {
          e.preventDefault();
          void load.run();
        }}
      >
        {(["action", "actor", "target"] as const).map((k) => (
          <label key={k}>
            {t(`audit.${k}`)}
            <input value={filter[k]} onChange={(e) => setFilter({ ...filter, [k]: e.target.value })} />
          </label>
        ))}
        <button type="submit" disabled={load.busy}>
          {t("audit.filter")}
        </button>
      </form>
      <ErrorText error={load.error} />
      {rows === null ? (
        <p>{t("common.loading")}</p>
      ) : rows.length === 0 ? (
        <p className="note">{t("audit.empty")}</p>
      ) : (
        <table className="audit" aria-label={t("audit.title")}>
          <thead>
            <tr>
              <th>{t("audit.at")}</th>
              <th>{t("audit.actor")}</th>
              <th>{t("audit.action")}</th>
              <th>{t("audit.target")}</th>
              <th>{t("audit.details")}</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.id}>
                <td>{new Date(r.at).toLocaleString()}</td>
                <td>
                  {r.actor_kind}
                  {r.actor_id && <div className="note">{r.actor_id}</div>}
                </td>
                <td>
                  <code>{r.action}</code>
                </td>
                <td>
                  <code>{r.target}</code>
                </td>
                <td>
                  <code className="details">{JSON.stringify(r.details)}</code>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {next && (
        <button type="button" onClick={() => load.run(next)} disabled={load.busy}>
          {t("audit.more")}
        </button>
      )}
    </section>
  );
}
