import { useEffect, useState } from "react";
import {
  ApiError,
  appHeaders,
  call,
  createPushProvider,
  deleteEmailSettings,
  deletePushProvider,
  getEmailSettings,
  listPushProviders,
  setEmailSettings,
  testEmailSettings,
  testPushProvider,
  updatePushProvider,
  type AppView,
  type EmailSettingsBody,
  type EmailSettingsView,
  type ProviderTest,
  type PushProviderSettings,
  type PushProviderView,
} from "../api";
import { t, tf } from "../copy";
import { ErrorText, useAction } from "../ui";

type Kind = "apns" | "fcm" | "webpush";

/** Push providers and the app's SMTP override, each with a test button (§13, §15.4). */
export function NotifyPage({ app }: { app: AppView }) {
  return (
    <section>
      <h1>{t("notify.title")}</h1>
      <p className="sub">{t("notify.intro")}</p>
      <PushProviders app={app} />
      <h2>{t("email.appTitle")}</h2>
      <p className="note">{t("email.appIntro")}</p>
      <EmailSettingsForm
        load={() => call(getEmailSettings({ headers: appHeaders(app.api_key) }))}
        save={(body) => call(setEmailSettings({ headers: appHeaders(app.api_key), body }))}
        test={(to) => call(testEmailSettings({ headers: appHeaders(app.api_key), body: { to } }))}
        remove={() => call(deleteEmailSettings({ headers: appHeaders(app.api_key) }))}
      />
    </section>
  );
}

/** Shows the result of a test call: success, or the error with one next action (REQ-UX-006). */
export function TestResult({ result, ok }: { result?: ProviderTest; ok: string }) {
  if (!result) return null;
  return result.ok ? (
    <p className="ok" role="status">
      {ok}
    </p>
  ) : (
    <div className="problems" role="alert">
      <b>{result.error}</b>
      {result.next_action && <p>{result.next_action}</p>}
    </div>
  );
}

function PushProviders({ app }: { app: AppView }) {
  const headers = appHeaders(app.api_key);
  const [list, setList] = useState<PushProviderView[] | null>(null);
  const [adding, setAdding] = useState<Kind | "">("");
  const load = useAction(async () => {
    setList((await call(listPushProviders({ headers }))).providers ?? []);
  });
  useEffect(() => {
    void load.run();
  }, [app.id]);
  const create = useAction(async (kind: Kind, form: FormData) => {
    await call(createPushProvider({ headers, body: { kind, ...providerBody(kind, form) } }));
    setAdding("");
    await load.run();
  });

  return (
    <>
      <h2>{t("push.title")}</h2>
      <ErrorText error={load.error} />
      {list === null ? (
        <p>{t("common.loading")}</p>
      ) : list.length === 0 ? (
        <p className="note">{t("push.none")}</p>
      ) : (
        list.map((p) => <ProviderCard key={p.id} app={app} provider={p} onChange={() => load.run()} />)
      )}
      <div className="actions">
        <label>
          {t("push.add")}
          <select value={adding} onChange={(e) => setAdding(e.currentTarget.value as Kind | "")}>
            <option value="">{t("push.choose")}</option>
            <option value="apns">{t("push.kind.apns")}</option>
            <option value="fcm">{t("push.kind.fcm")}</option>
            <option value="webpush">{t("push.kind.webpush")}</option>
          </select>
        </label>
      </div>
      {adding && (
        <form aria-label={t("push.newProvider")} onSubmit={(e) => (e.preventDefault(), create.run(adding, new FormData(e.currentTarget)))}>
          <ProviderFields kind={adding} />
          <div className="actions">
            <button type="submit" disabled={create.busy}>
              {t("push.create")}
            </button>
          </div>
          <ErrorText error={create.error} />
        </form>
      )}
    </>
  );
}

/** The request body of a provider form. Empty credential fields keep the stored value on a change. */
function providerBody(kind: Kind, form: FormData): Omit<PushProviderSettings, "kind"> {
  const v = (name: string) => {
    const s = String(form.get(name) ?? "").trim();
    return s === "" ? undefined : s;
  };
  if (kind === "apns") {
    return {
      name: v("name"),
      apns: {
        key_p8: v("key_p8"),
        key_id: v("key_id"),
        team_id: v("team_id"),
        bundle_id: v("bundle_id"),
        environment: form.get("environment") === "sandbox" ? "sandbox" : "production",
      },
    };
  }
  if (kind === "fcm") {
    const raw = v("service_account");
    let account: unknown;
    if (raw !== undefined) {
      try {
        account = JSON.parse(raw);
      } catch {
        throw new ApiError(400, t("push.fcm.badJson"));
      }
    }
    return { name: v("name"), fcm: account === undefined ? undefined : { service_account: account } };
  }
  return { name: v("name"), webpush: { subject: v("subject") } };
}

function ProviderFields({ kind, provider }: { kind: Kind; provider?: PushProviderView }) {
  const stored = !!provider;
  return (
    <div className="fields">
      {!provider && (
        <label>
          {t("push.name")}
          <input name="name" placeholder="default" pattern="[a-z0-9_\-]{1,64}" />
        </label>
      )}
      {kind === "apns" && (
        <>
          <label>
            {t("push.apns.keyId")}
            <input name="key_id" required={!stored} maxLength={10} defaultValue={provider?.key_id ?? ""} />
          </label>
          <label>
            {t("push.apns.teamId")}
            <input name="team_id" required={!stored} maxLength={10} defaultValue={provider?.team_id ?? ""} />
          </label>
          <label>
            {t("push.apns.bundleId")}
            <input name="bundle_id" required={!stored} defaultValue={provider?.bundle_id ?? ""} placeholder="com.example.app" />
          </label>
          <label>
            {t("push.apns.environment")}
            <select name="environment" defaultValue={provider?.environment ?? "production"}>
              <option value="production">{t("push.apns.production")}</option>
              <option value="sandbox">{t("push.apns.sandbox")}</option>
            </select>
          </label>
          <label>
            {stored ? t("push.apns.keyReplace") : t("push.apns.key")}
            <textarea
              className="code"
              name="key_p8"
              rows={4}
              required={!stored}
              spellCheck={false}
              placeholder="-----BEGIN PRIVATE KEY-----"
            />
          </label>
        </>
      )}
      {kind === "fcm" && (
        <label>
          {stored ? t("push.fcm.accountReplace") : t("push.fcm.account")}
          <textarea
            className="code"
            name="service_account"
            rows={5}
            required={!stored}
            spellCheck={false}
            placeholder='{"type": "service_account", ...}'
          />
        </label>
      )}
      {kind === "webpush" && (
        <label>
          {t("push.webpush.subject")}
          <input name="subject" required={!stored} defaultValue={provider?.subject ?? ""} placeholder="mailto:ops@example.com" />
        </label>
      )}
    </div>
  );
}

function ProviderCard({ app, provider, onChange }: { app: AppView; provider: PushProviderView; onChange: () => void }) {
  const headers = appHeaders(app.api_key);
  const path = { provider_id: provider.id };
  const kind = provider.kind as Kind;
  const [result, setResult] = useState<ProviderTest>();
  const save = useAction(async (form: FormData) => {
    await call(updatePushProvider({ headers, path, body: providerBody(kind, form) }));
    setResult(undefined);
    onChange();
  });
  const test = useAction(async (form: FormData) => {
    const user = String(form.get("user_id") ?? "").trim();
    setResult(await call(testPushProvider({ headers, path, body: user ? { user_id: user } : {} })));
    onChange();
  });
  const remove = useAction(async () => {
    await call(deletePushProvider({ headers, path }));
    onChange();
  });
  const okText = result && result.devices > 0 ? tf("push.testSent", { n: result.devices }) : t("push.testOk");
  return (
    <article className="provider" aria-label={`${t(`push.kind.${kind}`)} ${provider.name}`}>
      <h3>
        {t(`push.kind.${kind}`)} <span className="note">{provider.name}</span>
      </h3>
      <dl className="facts">
        {provider.public_key && (
          <>
            <dt>{t("push.webpush.publicKey")}</dt>
            <dd>
              <code>{provider.public_key}</code>
            </dd>
          </>
        )}
        {provider.client_email && (
          <>
            <dt>{t("push.fcm.client")}</dt>
            <dd>
              {provider.client_email} ({provider.project_id})
            </dd>
          </>
        )}
        <dt>{t("push.lastTest")}</dt>
        <dd>
          {provider.tested_at ? (
            <>
              <span className={provider.test_result === "ok" ? "ok" : "error"}>
                {provider.test_result === "ok" ? t("push.testPassed") : provider.test_result}
              </span>{" "}
              <span className="note">({new Date(provider.tested_at).toLocaleString()})</span>
            </>
          ) : (
            t("push.notTested")
          )}
        </dd>
      </dl>
      <form onSubmit={(e) => (e.preventDefault(), test.run(new FormData(e.currentTarget)))}>
        <div className="fields">
          <label>
            {t("push.testUser")}
            <input name="user_id" placeholder={t("push.testUserHint")} />
          </label>
        </div>
        <div className="actions">
          <button type="submit" disabled={test.busy}>
            {t("push.test")}
          </button>
          <button type="button" onClick={() => remove.run()} disabled={remove.busy}>
            {t("push.remove")}
          </button>
        </div>
      </form>
      <TestResult result={result} ok={okText} />
      <details>
        <summary>{t("push.edit")}</summary>
        <form onSubmit={(e) => (e.preventDefault(), save.run(new FormData(e.currentTarget)))}>
          <ProviderFields kind={kind} provider={provider} />
          <div className="actions">
            <button type="submit" disabled={save.busy}>
              {t("push.save")}
            </button>
          </div>
        </form>
      </details>
      <ErrorText error={save.error ?? test.error ?? remove.error} />
    </article>
  );
}

/** SMTP settings of the instance or of one app, with a test email (§13.3). */
export function EmailSettingsForm(props: {
  load: () => Promise<EmailSettingsView>;
  save: (body: EmailSettingsBody) => Promise<EmailSettingsView>;
  test: (to: string) => Promise<ProviderTest>;
  remove: () => Promise<unknown>;
}) {
  const [settings, setSettings] = useState<EmailSettingsView | null | undefined>(undefined);
  const [result, setResult] = useState<ProviderTest>();
  const load = useAction(async () => {
    try {
      setSettings(await props.load());
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) setSettings(null);
      else throw err;
    }
  });
  useEffect(() => {
    void load.run();
  }, []);
  const save = useAction(async (form: FormData) => {
    const v = (name: string) => String(form.get(name) ?? "").trim();
    const tls = v("tls") as "starttls" | "tls" | "none";
    const body: EmailSettingsBody = {
      host: v("host"),
      tls,
      from: v("from"),
      username: v("username"),
      digest_delay_min: Number(v("digest_delay_min")) || 30,
    };
    if (v("port")) body.port = Number(v("port"));
    if (v("password")) body.password = v("password");
    setSettings(await props.save(body));
    setResult(undefined);
  });
  const test = useAction(async (form: FormData) => {
    setResult(await props.test(String(form.get("to")).trim()));
  });
  const remove = useAction(async () => {
    await props.remove();
    setSettings(null);
    setResult(undefined);
  });
  if (settings === undefined) return load.error ? <ErrorText error={load.error} /> : <p>{t("common.loading")}</p>;
  return (
    <>
      <form onSubmit={(e) => (e.preventDefault(), save.run(new FormData(e.currentTarget)))}>
        <div className="fields">
          <label>
            {t("email.host")}
            <input name="host" required defaultValue={settings?.host ?? ""} placeholder="smtp.example.com" />
          </label>
          <label>
            {t("email.tls")}
            <select name="tls" defaultValue={settings?.tls ?? "starttls"}>
              <option value="starttls">{t("email.tls.starttls")}</option>
              <option value="tls">{t("email.tls.tls")}</option>
              <option value="none">{t("email.tls.none")}</option>
            </select>
          </label>
          <label>
            {t("email.port")}
            <input name="port" type="number" min={1} max={65535} defaultValue={settings?.port ?? ""} placeholder="587" />
          </label>
          <label>
            {t("email.username")}
            <input name="username" autoComplete="off" defaultValue={settings?.username ?? ""} />
          </label>
          <label>
            {settings?.password_set ? t("email.passwordReplace") : t("email.password")}
            <input name="password" type="password" autoComplete="new-password" />
          </label>
          <label>
            {t("email.from")}
            <input name="from" required defaultValue={settings?.from ?? ""} placeholder="Acme <chat@example.com>" />
          </label>
          <label>
            {t("email.delay")}
            <input name="digest_delay_min" type="number" min={1} max={1440} defaultValue={settings?.digest_delay_min ?? 30} />
          </label>
        </div>
        <div className="actions">
          <button type="submit" disabled={save.busy}>
            {t("email.save")}
          </button>
          {settings && (
            <button type="button" onClick={() => remove.run()} disabled={remove.busy}>
              {t("email.remove")}
            </button>
          )}
        </div>
        <ErrorText error={save.error ?? remove.error} />
      </form>
      {settings && (
        <form onSubmit={(e) => (e.preventDefault(), test.run(new FormData(e.currentTarget)))}>
          <div className="fields">
            <label>
              {t("email.testTo")}
              <input name="to" type="email" required placeholder="you@example.com" />
            </label>
          </div>
          <div className="actions">
            <button type="submit" disabled={test.busy}>
              {t("email.test")}
            </button>
          </div>
          <ErrorText error={test.error} />
        </form>
      )}
      <TestResult result={result} ok={t("email.testOk")} />
    </>
  );
}
