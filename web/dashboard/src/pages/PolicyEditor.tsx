import { useEffect, useMemo, useRef, useState } from "react";
import {
  addPolicyVersion,
  ApiError,
  appHeaders,
  call,
  createChannelType,
  getPolicyTemplate,
  listPolicyVersions,
  validatePolicy,
  type AppView,
  type Definition,
  type Metadata,
  type PolicyProblem,
  type PolicyTemplateView,
  type PolicyVersionSummary,
} from "../api";
import { t, tf } from "../copy";
import { ErrorText, Link, useAction } from "../ui";
import { Avatar, PartyTag, levels, partyLabel, type Level } from "./identity";

/** The metadata controls and their choices (§9.6). */
const metadataChoices: { [K in keyof Metadata]: Metadata[K][] } = {
  receipts: ["none", "count", "rendered"],
  typing: ["none", "rendered"],
  presence: ["none", "rendered"],
  reaction_authors: ["counts", "rendered"],
  member_list: ["own_party_only", "rendered"],
  edit_history: ["none", "auditors"],
  timestamps: ["hour", "minute", "exact"],
  file_names: ["replace", "keep"],
};

const levelText: Record<Level, string> = { full: "Full", alias: "Alias", hidden: "Hidden" };

/** The policy template editor: a matrix per stage with live validation, metadata, a preview and new versions. */
export function PolicyEditorPage({ app, templateId }: { app: AppView; templateId: string }) {
  const headers = appHeaders(app.api_key);
  const [tpl, setTpl] = useState<PolicyTemplateView | null>(null);
  const [versions, setVersions] = useState<PolicyVersionSummary[]>([]);
  const [def, setDef] = useState<Definition | null>(null);
  const [stage, setStage] = useState("");
  const [problems, setProblems] = useState<PolicyProblem[]>([]);
  const [checked, setChecked] = useState(false);
  const [notice, setNotice] = useState("");
  const admin = app.role === "app_admin";

  const load = useAction(async () => {
    const x = await call(getPolicyTemplate({ headers, path: { template_id: templateId } }));
    setTpl(x);
    setDef(structuredClone(x.definition));
    setStage((s) => s || x.definition.stages?.[0] || "");
    setVersions((await call(listPolicyVersions({ headers, path: { template_id: templateId } }))).versions ?? []);
  });
  useEffect(() => {
    void load.run();
  }, [templateId]);

  // Live validation: the server checks the draft a moment after each change.
  const seq = useRef(0);
  useEffect(() => {
    if (!def) return;
    const n = ++seq.current;
    setChecked(false);
    const timer = setTimeout(async () => {
      try {
        const r = await call(validatePolicy({ headers, body: { definition: def } }));
        if (n === seq.current) {
          setProblems(r.problems ?? []);
          setChecked(true);
        }
      } catch (err) {
        if (n === seq.current) setProblems([{ field: "", message: err instanceof Error ? err.message : String(err) }]);
      }
    }, 300);
    return () => clearTimeout(timer);
  }, [def]);

  const save = useAction(async () => {
    if (!def) return;
    setNotice("");
    try {
      const v = await call(addPolicyVersion({ headers, path: { template_id: templateId }, body: { definition: def } }));
      setTpl(v);
      setVersions((await call(listPolicyVersions({ headers, path: { template_id: templateId } }))).versions ?? []);
      setNotice(tf("editor.saved", { version: v.latest_version }));
    } catch (err) {
      if (err instanceof ApiError && err.errors.length) {
        setProblems(err.errors.map((e) => ({ field: e.location ?? "", message: e.message ?? "" })));
      }
      throw err;
    }
  });
  const makeType = useAction(async (form: FormData) => {
    const name = String(form.get("type")).trim();
    await call(createChannelType({ headers, body: { name, policy_template_id: templateId } }));
    setNotice(tf("editor.typeCreated", { name }));
  });

  const byField = useMemo(() => {
    const m = new Map<string, string>();
    for (const p of problems) if (!m.has(p.field)) m.set(p.field, p.message);
    return m;
  }, [problems]);

  if (!tpl || !def) return load.error ? <ErrorText error={load.error} /> : <p>{t("common.loading")}</p>;
  const parties = def.parties ?? [];
  const stages = def.stages ?? [];
  const changed = JSON.stringify(def) !== JSON.stringify(tpl.definition);
  const update = (fn: (d: Definition) => void) => {
    const d = structuredClone(def);
    fn(d);
    setDef(d);
  };
  const stageProblems = (s: string) => problems.filter((p) => p.field.startsWith(`matrix.${s}.`) || p.field === `matrix.${s}`).length;

  return (
    <section>
      <p>
        <Link to={`/apps/${app.id}/policies`}>{t("policies.title")}</Link>
      </p>
      <h1>{tpl.name}</h1>
      <p className="sub">{tf(changed ? "editor.draft" : "editor.version", { version: tpl.latest_version + (changed ? 1 : 0) })}</p>
      {notice && (
        <p className="notice" role="status">
          {notice}
        </p>
      )}

      <h2>{t("editor.matrix")}</h2>
      <p className="note">{t("editor.matrixNote")}</p>
      <div className="stagetabs" role="group" aria-label={t("editor.stages")}>
        {stages.map((s, i) => {
          const n = stageProblems(s);
          return (
            <button key={s} type="button" aria-pressed={s === stage} className={n ? "err" : undefined} onClick={() => setStage(s)}>
              {i + 1}. {s}
              {n > 0 && ` · ${tf(n === 1 ? "editor.problem" : "editor.problems", { n })}`}
            </button>
          );
        })}
      </div>
      <table className="mx">
        <caption className="note" style={{ textAlign: "left", captionSide: "bottom" }}>
          {tf("editor.caption", { stage })}
        </caption>
        <thead>
          <tr>
            <th scope="col">{t("editor.corner")}</th>
            {parties.map((p) => (
              <th key={p.name} scope="col">
                <PartyTag def={def} party={p.name} />
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {parties.map((v) => (
            <tr key={v.name}>
              <th scope="row">
                <PartyTag def={def} party={v.name} />
              </th>
              {parties.map((s) => {
                const field = `matrix.${stage}.${v.name}.${s.name}`;
                const level = (def.matrix?.[stage]?.[v.name]?.[s.name] ?? "") as Level | "";
                const err = byField.get(field);
                return (
                  <td key={s.name}>
                    <div className={`cell ${level}${err ? " bad" : ""}`}>
                      <i aria-hidden="true" />
                      <select
                        aria-label={tf("editor.cellLabel", { viewer: v.label, subject: s.label, stage })}
                        aria-invalid={err ? true : undefined}
                        disabled={!admin}
                        value={level}
                        onChange={(e) =>
                          update((d) => {
                            d.matrix[stage] ??= {};
                            d.matrix[stage]![v.name] ??= {};
                            d.matrix[stage]![v.name]![s.name] = e.target.value;
                          })
                        }
                      >
                        {level === "" && <option value="">{t("editor.unset")}</option>}
                        {levels.map((l) => (
                          <option key={l} value={l}>
                            {levelText[l]}
                          </option>
                        ))}
                      </select>
                    </div>
                    {err && <div className="errtext">{err}</div>}
                  </td>
                );
              })}
            </tr>
          ))}
        </tbody>
      </table>
      <div className="legend">
        <span className="full">
          <i aria-hidden="true" />
          {t("editor.legendFull")}
        </span>
        <span className="alias">
          <i aria-hidden="true" />
          {t("editor.legendAlias")}
        </span>
        <span className="hidden">
          <i aria-hidden="true" />
          {tf("editor.legendHidden", { label: def.hidden_label })}
        </span>
      </div>
      {problems.length > 0 ? (
        <div className="problems" role="status">
          <b>{tf(problems.length === 1 ? "editor.problem" : "editor.problems", { n: problems.length })}.</b>
          <ul>
            {problems.map((p, i) => (
              <li key={i}>
                {p.field && <code>{p.field}</code>} {p.message}
              </li>
            ))}
          </ul>
        </div>
      ) : (
        checked && (
          <p className="ok" role="status">
            {t("editor.valid")}
          </p>
        )
      )}

      <h2>{t("editor.metadata")}</h2>
      <div className="fields">
        {(Object.keys(metadataChoices) as (keyof Metadata)[]).map((k) => (
          <label key={k}>
            {k.replace(/_/g, " ")}
            <select
              value={def.metadata[k]}
              disabled={!admin}
              onChange={(e) => update((d) => ((d.metadata as Record<string, string>)[k] = e.target.value))}
            >
              {metadataChoices[k].map((c) => (
                <option key={c} value={c}>
                  {c.replace(/_/g, " ")}
                </option>
              ))}
            </select>
          </label>
        ))}
        <label>
          {t("editor.nameGuard")}
          <select
            value={def.name_guard}
            disabled={!admin}
            onChange={(e) => update((d) => (d.name_guard = e.target.value as Definition["name_guard"]))}
          >
            <option value="off">off</option>
            <option value="warn">warn</option>
            <option value="block">block</option>
          </select>
        </label>
        <label>
          {t("editor.hiddenLabel")}
          <input
            value={def.hidden_label}
            disabled={!admin}
            maxLength={40}
            onChange={(e) => update((d) => (d.hidden_label = e.target.value))}
          />
        </label>
      </div>

      <JsonEditor def={def} disabled={!admin} onApply={setDef} />

      {admin && (
        <div className="actions">
          <button
            type="button"
            className="primary"
            disabled={!changed || problems.length > 0 || !checked || save.busy}
            onClick={() => save.run()}
          >
            {tf("editor.save", { version: tpl.latest_version + 1 })}
          </button>
          {changed && (
            <button type="button" onClick={() => setDef(structuredClone(tpl.definition))}>
              {t("editor.discard")}
            </button>
          )}
          <ErrorText error={save.error} />
        </div>
      )}

      <h2>{t("editor.preview")}</h2>
      <Preview def={def} stage={stage} />

      {admin && (
        <>
          <h2>{t("editor.useTitle")}</h2>
          <p className="note">{t("editor.useNote")}</p>
          <form className="row" onSubmit={(e) => (e.preventDefault(), makeType.run(new FormData(e.currentTarget)))}>
            <label>
              {t("editor.typeName")}
              <input name="type" required maxLength={64} pattern="[a-z0-9_-]+" title={t("editor.typeRule")} />
            </label>
            <button type="submit" disabled={makeType.busy}>
              {t("editor.makeType")}
            </button>
          </form>
          <ErrorText error={makeType.error} />
        </>
      )}

      <h2>{t("editor.versions")}</h2>
      <table>
        <thead>
          <tr>
            <th>{t("policies.version")}</th>
            <th>{t("editor.by")}</th>
            <th>{t("editor.at")}</th>
          </tr>
        </thead>
        <tbody>
          {versions.map((v) => (
            <tr key={v.version_id}>
              <td>{v.version}</td>
              <td>{v.created_by}</td>
              <td>{new Date(v.created_at).toLocaleString()}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  );
}

/** The whole definition as JSON, for the fields that have no control: parties, stages, aliases, audiences, signing. */
function JsonEditor({ def, disabled, onApply }: { def: Definition; disabled: boolean; onApply: (d: Definition) => void }) {
  const [text, setText] = useState(() => JSON.stringify(def, null, 2));
  const [error, setError] = useState("");
  useEffect(() => setText(JSON.stringify(def, null, 2)), [def]);
  return (
    <details>
      <summary>{t("editor.json")}</summary>
      <label>
        {t("editor.jsonLabel")}
        <textarea className="code" rows={18} value={text} disabled={disabled} onChange={(e) => setText(e.target.value)} />
      </label>
      {!disabled && (
        <button
          type="button"
          onClick={() => {
            try {
              onApply(JSON.parse(text) as Definition);
              setError("");
            } catch (err) {
              setError(err instanceof Error ? err.message : String(err));
            }
          }}
        >
          {t("editor.jsonApply")}
        </button>
      )}
      {error && (
        <p className="error" role="alert">
          {error}
        </p>
      )}
    </details>
  );
}

/**
 * What one member sees of sample members at a stage. The preview runs in the browser from the draft; it uses no
 * real users.
 */
function Preview({ def, stage }: { def: Definition; stage: string }) {
  const parties = def.parties ?? [];
  const [viewer, setViewer] = useState(parties[0]?.name ?? "");
  const samples = parties.flatMap((p) => [1, 2].map((n) => ({ party: p.name, real: `${p.label} sample ${n}`, n })));
  const shown = samples.map((s) => {
    const level = (s.party === viewer && s.n === 1 ? "full" : (def.matrix?.[stage]?.[viewer]?.[s.party] ?? "hidden")) as Level;
    const name =
      level === "full"
        ? s.real
        : level === "alias"
          ? (def.aliases?.[s.party] ?? `${partyLabel(def, s.party)} {n}`).replace("{n}", String(s.n))
          : def.hidden_label;
    return { ...s, level, name, self: s.party === viewer && s.n === 1 };
  });
  return (
    <div>
      <label style={{ maxWidth: "20rem" }}>
        {t("editor.previewAs")}
        <select value={viewer} onChange={(e) => setViewer(e.target.value)}>
          {parties.map((p) => (
            <option key={p.name} value={p.name}>
              {p.label}
            </option>
          ))}
        </select>
      </label>
      <div className="preview">
        <div className="banner">{tf("editor.previewBanner", { party: partyLabel(def, viewer), stage })}</div>
        <ol>
          {shown.map((s) => (
            <li key={s.real}>
              <Avatar name={s.name} level={s.level} />
              <div>
                <div className="who">
                  <span className={s.level === "alias" ? "aliasname" : undefined}>{s.self ? t("editor.you") : s.name}</span>
                  <PartyTag def={def} party={s.level === "hidden" ? undefined : s.party} />
                </div>
                <p className="note">{levelText[s.level]}</p>
              </div>
            </li>
          ))}
        </ol>
      </div>
    </div>
  );
}
