import { useEffect, useState } from "react";
import {
  appHeaders,
  call,
  exportChannel,
  getChannel,
  getExport,
  getHistory,
  listChannelMembers,
  listChannels,
  releaseChannelLegalHold,
  setChannelLegalHold,
  verifyRecordChannel,
  type AppView,
  type ChainReport,
  type ExportView,
  type ChannelItem,
  type HistoryItem,
  type Member,
} from "../api";
import { t, tf } from "../copy";
import { ErrorText, useAction } from "../ui";
import { Avatar, PartyTag } from "./identity";

/** The channels of an app, and view-as: a channel rendered exactly as one member's client gets it (§9.10). */
export function ChannelsPage({ app }: { app: AppView }) {
  const headers = appHeaders(app.api_key);
  const [items, setItems] = useState<ChannelItem[] | null>(null);
  const [cursor, setCursor] = useState<string>();
  const [selected, setSelected] = useState<string>();
  const load = useAction(async (more?: string) => {
    const page = await call(listChannels({ headers, query: { limit: 50, sort: "last_visible_at", cursor: more } }));
    setItems((cur) => [...(more ? (cur ?? []) : []), ...(page.channels ?? [])]);
    setCursor(page.next_cursor || undefined);
  });
  useEffect(() => {
    void load.run();
  }, [app.id]);

  return (
    <section>
      <h1>{t("channels.title")}</h1>
      <p className="sub">{t("channels.intro")}</p>
      <ErrorText error={load.error} />
      {items === null ? (
        <p>{t("common.loading")}</p>
      ) : items.length === 0 ? (
        <p className="note">{t("channels.empty")}</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>{t("channels.cid")}</th>
              <th>{t("channels.name")}</th>
              <th>{t("channels.members")}</th>
              <th>{t("channels.stage")}</th>
              <th>
                <span className="sr">{t("channels.actions")}</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {items.map((it) => (
              <tr key={it.channel.cid} aria-selected={selected === it.channel.cid}>
                <td>
                  <code>{it.channel.cid}</code>
                </td>
                <td>{it.channel.name}</td>
                <td>{it.channel.member_count}</td>
                <td>{it.channel.policy?.stage ?? ""}</td>
                <td>
                  <button type="button" onClick={() => setSelected(it.channel.cid)}>
                    {t("channels.open")}
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {cursor && (
        <button type="button" onClick={() => load.run(cursor)} disabled={load.busy}>
          {t("channels.more")}
        </button>
      )}
      {selected && <ChannelDetail key={selected} app={app} cid={selected} />}
    </section>
  );
}

function path(cid: string) {
  const [type = "", id = ""] = cid.split(/:(.*)/s);
  return { type, id };
}

function ChannelDetail({ app, cid }: { app: AppView; cid: string }) {
  const headers = appHeaders(app.api_key);
  const [members, setMembers] = useState<Member[]>([]);
  const [viewer, setViewer] = useState("");
  const [view, setView] = useState<{ channel: ChannelItem; items: HistoryItem[] } | null>(null);
  const load = useAction(async () => {
    setMembers((await call(listChannelMembers({ headers, path: path(cid) }))).members ?? []);
  });
  useEffect(() => {
    void load.run();
  }, [cid]);
  const viewAs = useAction(async () => {
    const query = { as_user: viewer };
    const channel = await call(getChannel({ headers, path: path(cid), query }));
    const history = await call(getHistory({ headers, path: path(cid), query: { ...query, limit: 50 } }));
    setView({ channel, items: history.items ?? [] });
  });

  return (
    <>
      <h2>{cid}</h2>
      <ErrorText error={load.error} />
      <form className="row" onSubmit={(e) => (e.preventDefault(), viewAs.run())}>
        <label>
          {t("channels.viewAsMember")}
          <select required value={viewer} onChange={(e) => setViewer(e.target.value)}>
            <option value="">{t("channels.pickMember")}</option>
            {members.map((m) => (
              <option key={m.user.id} value={m.user.id}>
                {m.user.name ? `${m.user.name} (${m.user.id})` : m.user.id}
                {m.user.party ? ` · ${m.user.party}` : ""}
              </option>
            ))}
          </select>
        </label>
        <button type="submit" className="primary" disabled={!viewer || viewAs.busy}>
          {t("channels.viewAs")}
        </button>
      </form>
      <p className="note">{t("channels.auditNote")}</p>
      <ErrorText error={viewAs.error} />
      {view && <Rendered view={view} />}
      <RecordPanel app={app} cid={cid} />
    </>
  );
}

/** Legal hold, the chain check and the full export of a channel (§10.3, §10.5). */
function RecordPanel({ app, cid }: { app: AppView; cid: string }) {
  const headers = appHeaders(app.api_key);
  const [state, setState] = useState<{ record: boolean; held: boolean } | null>(null);
  const [reason, setReason] = useState("");
  const [report, setReport] = useState<ChainReport | null>(null);
  const [job, setJob] = useState<ExportView | null>(null);
  const load = useAction(async () => {
    const it = await call(getChannel({ headers, path: path(cid) }));
    setState({ record: it.channel.record, held: !!it.channel.legal_hold });
  });
  useEffect(() => {
    void load.run();
  }, [cid]);
  const hold = useAction(async () => {
    const body = { reason };
    const r = state?.held
      ? await call(releaseChannelLegalHold({ headers, path: path(cid), body }))
      : await call(setChannelLegalHold({ headers, path: path(cid), body }));
    setState((cur) => cur && { ...cur, held: r.held });
    setReason("");
  });
  const verify = useAction(async () => {
    setReport(await call(verifyRecordChannel({ headers, path: path(cid) })));
  });
  const exportIt = useAction(async () => {
    let v = await call(exportChannel({ headers, path: path(cid), body: { view: "full", include_record: state?.record } }));
    setJob(v);
    while (v.status === "pending") {
      await new Promise((r) => setTimeout(r, 500));
      v = await call(getExport({ headers, path: { export_id: v.id } }));
      setJob(v);
    }
  });
  if (!state) return <ErrorText error={load.error} />;
  return (
    <section className="records" aria-labelledby="records-title">
      <h3 id="records-title">{state.record ? t("records.titleRecord") : t("records.titleStandard")}</h3>
      <p className="note">{state.held ? t("records.held") : t("records.notHeld")}</p>
      <form className="row" onSubmit={(e) => (e.preventDefault(), hold.run())}>
        <label>
          {t("records.reason")}
          <input value={reason} maxLength={2000} onChange={(e) => setReason(e.target.value)} />
        </label>
        <button type="submit" disabled={hold.busy}>
          {state.held ? t("records.release") : t("records.hold")}
        </button>
      </form>
      <ErrorText error={hold.error} />
      <div className="row">
        {state.record && (
          <button type="button" onClick={() => verify.run()} disabled={verify.busy}>
            {t("records.verify")}
          </button>
        )}
        <button type="button" onClick={() => exportIt.run()} disabled={exportIt.busy}>
          {t("records.export")}
        </button>
      </div>
      <ErrorText error={verify.error ?? exportIt.error} />
      {report && (
        <p className={report.valid ? "note" : "error"} role="status">
          {report.valid
            ? tf("records.valid", { rows: report.rows, anchors: report.anchors })
            : tf("records.broken", { rseq: report.broken_rseq ?? 0, reason: report.reason ?? "" })}
        </p>
      )}
      {job && (
        <p className="note" role="status">
          {job.status === "pending" && t("records.exporting")}
          {job.status === "failed" && (job.error ?? t("records.exportFailed"))}
          {job.status === "done" && job.download && <a href={job.download}>{t("records.download")}</a>}
        </p>
      )}
    </section>
  );
}

/** The channel as the member's client gets it: the same JSON, drawn the way the widget draws it. */
function Rendered({ view }: { view: { channel: ChannelItem; items: HistoryItem[] } }) {
  const p = view.channel.channel.policy;
  const messages = [...view.items].reverse();
  return (
    <>
      <div className="preview">
        {p && (
          <div className="banner">
            {tf("channels.viewBanner", { party: p.party_label ?? p.party ?? "", alias: p.alias ?? "", stage: p.stage })}
          </div>
        )}
        <ol aria-label={t("channels.messages")}>
          {messages.length === 0 && <li className="note">{t("channels.noMessages")}</li>}
          {messages.map((it) =>
            it.message ? (
              <li key={it.seq}>
                <Avatar name={it.message.user?.name ?? "?"} level={it.message.user?.level} />
                <div>
                  <div className="who">
                    <span className={it.message.user?.level === "alias" ? "aliasname" : undefined}>
                      {it.message.user?.name ?? t("channels.system")}
                    </span>
                    <PartyTag def={p ? { parties: p.parties } : undefined} party={it.message.user?.party} />
                    <span className="time">{new Date(it.message.created_at).toLocaleString()}</span>
                  </div>
                  {it.message.audience?.length ? (
                    <div className="restricted">
                      <small>{tf("channels.restricted", { parties: it.message.audience.join(", ") })}</small>
                      <p>{it.message.text}</p>
                    </div>
                  ) : (
                    <p>
                      {it.message.type === "deleted"
                        ? t("channels.deleted")
                        : it.message.erased
                          ? t("channels.erased")
                          : it.message.text}
                    </p>
                  )}
                </div>
              </li>
            ) : (
              <li key={it.seq} className="note">
                {tf("channels.skipped", { seq: it.seq })}
              </li>
            ),
          )}
        </ol>
      </div>
      <details>
        <summary>{t("channels.json")}</summary>
        <pre className="json">{JSON.stringify({ channel: view.channel, items: view.items }, null, 2)}</pre>
      </details>
    </>
  );
}
