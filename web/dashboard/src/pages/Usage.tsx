import { useEffect, useState } from "react";
import { appHeaders, call, getUsage, type AppView, type UsageDay } from "../api";
import { t } from "../copy";
import { ErrorText, useAction } from "../ui";

const day = (d: Date) => d.toISOString().slice(0, 10);

function bytes(n: number): string {
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return `${n.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

/** Usage of an app per UTC day: monthly active users, peak connections, messages and storage (REQ-OPS-004, §15.4). */
export function UsagePage({ app }: { app: AppView }) {
  const headers = appHeaders(app.api_key);
  const now = new Date();
  const [range, setRange] = useState({
    from: day(new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), 1))),
    to: day(now),
  });
  const [days, setDays] = useState<UsageDay[] | null>(null);

  const load = useAction(async () => {
    const list = await call(getUsage({ headers, query: { from: range.from, to: range.to } }));
    setDays((list.days ?? []).slice().reverse());
  });
  useEffect(() => {
    void load.run();
  }, [app.id]);

  const last = days?.[0];
  return (
    <section>
      <h1>{t("usage.title")}</h1>
      <p className="sub">{t("usage.intro")}</p>
      <form
        className="row"
        onSubmit={(e) => {
          e.preventDefault();
          void load.run();
        }}
      >
        <label>
          {t("usage.from")}
          <input type="date" required value={range.from} onChange={(e) => setRange({ ...range, from: e.target.value })} />
        </label>
        <label>
          {t("usage.to")}
          <input type="date" required value={range.to} onChange={(e) => setRange({ ...range, to: e.target.value })} />
        </label>
        <button type="submit" disabled={load.busy}>
          {t("usage.show")}
        </button>
      </form>
      <ErrorText error={load.error} />
      {days === null ? (
        <p>{t("common.loading")}</p>
      ) : days.length === 0 ? (
        <p className="note">{t("usage.empty")}</p>
      ) : (
        <>
          {last && (
            <dl className="stats">
              <div>
                <dt>{t("usage.mau")}</dt>
                <dd>{last.mau.toLocaleString()}</dd>
              </div>
              <div>
                <dt>{t("usage.storage")}</dt>
                <dd>{bytes(last.storage_bytes)}</dd>
              </div>
            </dl>
          )}
          <div className="scroll-x">
            <table className="usage" aria-label={t("usage.title")}>
              <thead>
                <tr>
                  <th>{t("usage.day")}</th>
                  <th>{t("usage.mau")}</th>
                  <th>{t("usage.mauNew")}</th>
                  <th>{t("usage.peak")}</th>
                  <th>{t("usage.messages")}</th>
                  <th>{t("usage.storage")}</th>
                </tr>
              </thead>
              <tbody>
                {days.map((d) => (
                  <tr key={d.day}>
                    <td>{d.day}</td>
                    <td>{d.mau.toLocaleString()}</td>
                    <td>{d.mau_new.toLocaleString()}</td>
                    <td>{d.peak_connections.toLocaleString()}</td>
                    <td>{d.messages.toLocaleString()}</td>
                    <td>{bytes(d.storage_bytes)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </section>
  );
}
