import { useEffect, useState } from "react";
import {
  ApiError,
  appHeaders,
  call,
  deleteHook,
  getHook,
  listChannelTypes,
  putHook,
  testHook,
  type AppView,
  type ChannelTypeView,
  type HookTestResult,
  type HookView,
} from "../api";
import { t, tf } from "../copy";
import { CopyValue, ErrorText, useAction } from "../ui";

/** The before-send hook of each channel type: settings, state, test and secret rotation (§12.2, §15.4). */
export function HooksPage({ app }: { app: AppView }) {
  const headers = appHeaders(app.api_key);
  const [types, setTypes] = useState<ChannelTypeView[] | null>(null);
  const [type, setType] = useState<string>();
  const load = useAction(async () => {
    const list = (await call(listChannelTypes({ headers }))).channel_types ?? [];
    setTypes(list);
    if (!type && list.length) setType(list[0].name);
  });
  useEffect(() => {
    void load.run();
  }, [app.id]);

  return (
    <section>
      <h1>{t("hooks.title")}</h1>
      <p className="sub">{t("hooks.intro")}</p>
      <ErrorText error={load.error} />
      {types === null ? (
        <p>{t("common.loading")}</p>
      ) : types.length === 0 ? (
        <p className="note">{t("hooks.noTypes")}</p>
      ) : (
        <>
          <label>
            {t("hooks.channelType")}
            <select value={type} onChange={(e) => setType(e.currentTarget.value)}>
              {types.map((ct) => (
                <option key={ct.name} value={ct.name}>
                  {ct.name}
                </option>
              ))}
            </select>
          </label>
          {type && <HookEditor key={type} app={app} type={types.find((ct) => ct.name === type)!} />}
        </>
      )}
    </section>
  );
}

function HookEditor({ app, type }: { app: AppView; type: ChannelTypeView }) {
  const headers = appHeaders(app.api_key);
  const path = { name: type.name };
  const [hook, setHook] = useState<HookView | null | undefined>(undefined);
  const [secret, setSecret] = useState<string>();
  const [test, setTest] = useState<HookTestResult>();
  const strict = type.record || !!type.policy_template_id;

  const load = useAction(async () => {
    try {
      setHook(await call(getHook({ headers, path })));
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) setHook(null);
      else throw err;
    }
  });
  useEffect(() => {
    void load.run();
  }, [type.name]);

  const save = useAction(async (form: FormData) => {
    const h = await call(
      putHook({
        headers,
        path,
        body: {
          url: String(form.get("url")).trim(),
          timeout_ms: Number(form.get("timeout_ms")),
          failure_mode: form.get("failure_mode") === "reject" ? "reject" : "allow",
          enabled: form.get("enabled") === "on",
        },
      }),
    );
    if (h.secret) setSecret(h.secret);
    setHook(h);
  });
  const rotate = useAction(async () => {
    const h = await call(putHook({ headers, path, body: { rotate_secret: true } }));
    if (h.secret) setSecret(h.secret);
    setHook(h);
  });
  const runTest = useAction(async () => {
    setTest(await call(testHook({ headers, path })));
  });
  const remove = useAction(async () => {
    await call(deleteHook({ headers, path }));
    setHook(null);
    setTest(undefined);
  });

  if (hook === undefined) return load.error ? <ErrorText error={load.error} /> : <p>{t("common.loading")}</p>;
  return (
    <>
      {hook && (
        <dl className="facts">
          <dt>{t("hooks.state")}</dt>
          <dd>
            <span className={hook.state === "active" ? "ok" : "error"}>{hook.state}</span>
            {hook.paused_until && <> {tf("hooks.pausedUntil", { at: new Date(hook.paused_until).toLocaleString() })}</>}
          </dd>
          {hook.recent_failure && (
            <>
              <dt>{t("hooks.lastFailure")}</dt>
              <dd>
                {hook.recent_failure}
                {hook.last_failure_at && <span className="note"> ({new Date(hook.last_failure_at).toLocaleString()})</span>}
              </dd>
            </>
          )}
          <dt>{t("hooks.secret")}</dt>
          <dd>
            <code>…{hook.secret_last4}</code>
          </dd>
        </dl>
      )}
      {secret && (
        <div className="notice">
          <p>{t("hooks.secretOnce")}</p>
          <CopyValue label={t("hooks.secret")} value={secret} />
        </div>
      )}
      <form onSubmit={(e) => (e.preventDefault(), save.run(new FormData(e.currentTarget)))}>
        <div className="fields">
          <label>
            {t("hooks.url")}
            <input name="url" type="url" required defaultValue={hook?.url ?? ""} placeholder="https://moderation.example.com/before-send" />
          </label>
          <label>
            {t("hooks.timeout")}
            <input name="timeout_ms" type="number" min={100} max={5000} defaultValue={hook?.timeout_ms ?? 1500} />
          </label>
          <label>
            {t("hooks.failureMode")}
            <select name="failure_mode" defaultValue={hook?.failure_mode ?? (strict ? "reject" : "allow")}>
              <option value="allow">{t("hooks.failureMode.allow")}</option>
              <option value="reject">{t("hooks.failureMode.reject")}</option>
            </select>
          </label>
        </div>
        <label className="check">
          <input type="checkbox" name="enabled" defaultChecked={hook?.enabled ?? true} /> {t("hooks.enabled")}
        </label>
        {strict && <p className="note">{t("hooks.strictNote")}</p>}
        <div className="actions">
          <button type="submit" disabled={save.busy}>
            {hook ? t("hooks.save") : t("hooks.create")}
          </button>
          {hook && (
            <>
              <button type="button" onClick={() => runTest.run()} disabled={runTest.busy}>
                {t("hooks.test")}
              </button>
              <button type="button" onClick={() => rotate.run()} disabled={rotate.busy}>
                {t("hooks.rotate")}
              </button>
              <button type="button" onClick={() => remove.run()} disabled={remove.busy}>
                {t("hooks.remove")}
              </button>
            </>
          )}
        </div>
        <ErrorText error={save.error ?? runTest.error ?? rotate.error ?? remove.error} />
      </form>
      {test &&
        (test.ok ? (
          <p className="ok" role="status">
            {tf("hooks.testOk", { action: test.action ?? "" })}
          </p>
        ) : (
          <div className="problems" role="alert">
            <b>{test.error}</b>
            {test.next_action && <p>{test.next_action}</p>}
          </div>
        ))}
    </>
  );
}
