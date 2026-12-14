// The React example. The widget's custom elements render the chat; @parley/react hooks give the host page the
// user, the unread total and the connection state from the same client.
import type { ParleyClient } from "@parley/client";
import { ParleyProvider, useInbox, useParley } from "@parley/react";
import { Parley } from "@parley/widget";
import { useEffect, useState, type FormEvent } from "react";
import { createRoot } from "react-dom/client";

declare module "react" {
  // eslint-disable-next-line @typescript-eslint/no-namespace
  namespace JSX {
    interface IntrinsicElements {
      "parley-inbox": { cid?: string };
      "parley-channel": { cid?: string };
      "parley-launcher": object;
    }
  }
}

async function getToken(user_id: string, name: string): Promise<{ token: string; api_key: string }> {
  const res = await fetch("/token", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ user_id, name }),
  });
  const body = await res.json();
  if (!res.ok) throw new Error(body.error || "token request failed");
  return body;
}

function SignIn({ onClient }: { onClient: (c: ParleyClient) => void }) {
  const [servers, setServers] = useState<string[]>([]);
  const [error, setError] = useState("");
  useEffect(() => {
    fetch("/servers")
      .then((r) => r.json())
      .then(setServers);
  }, []);
  const submit = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    setError("");
    const f = new FormData(e.currentTarget);
    try {
      const user_id = String(f.get("user_id"));
      const name = String(f.get("name") || user_id);
      const first = await getToken(user_id, name);
      let token: string | undefined = first.token;
      onClient(
        await Parley.init({
          baseUrl: String(f.get("server")),
          apiKey: first.api_key,
          tokenProvider: async () => {
            if (token) {
              const t = token;
              token = undefined;
              return t;
            }
            return (await getToken(user_id, name)).token;
          },
        }),
      );
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  };
  return (
    <main id="signin" className="card">
      <h1>Parley example (React)</h1>
      <form onSubmit={submit}>
        <label>
          Server
          <select name="server" id="server">
            {servers.map((s, i) => (
              <option key={s} value={s}>{`Node ${i + 1} (${new URL(s).host})`}</option>
            ))}
          </select>
        </label>
        <label>
          User ID <input name="user_id" required autoComplete="off" />
        </label>
        <label>
          Display name <input name="name" autoComplete="off" />
        </label>
        <button type="submit">Sign in</button>
        <p className="error" role="alert">
          {error}
        </p>
      </form>
    </main>
  );
}

function Chat() {
  const client = useParley();
  const { me, totalUnread, connection } = useInbox();
  const [cid, setCid] = useState<string>();
  const [view, setView] = useState<"inbox" | "channel">("inbox");
  const [error, setError] = useState("");
  const open = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const form = e.currentTarget;
    const other = String(new FormData(form).get("other")).trim();
    setError("");
    try {
      const item = await client.createChannel({ type: "messaging", members: [me!.id, other] });
      setCid(item.channel.cid);
      form.reset();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  };
  return (
    <div id="app">
      <header className="top">
        <strong>{me?.name}</strong>
        <span className="badge" id="total">
          {totalUnread ? String(totalUnread) : ""}
        </span>
        <span className="state" id="state">
          {connection === "open" ? "" : connection}
        </span>
        <form className="inline" onSubmit={open}>
          <input name="other" required placeholder="User ID for a 1:1" autoComplete="off" />
          <button type="submit">Open 1:1</button>
        </form>
        <nav className="views">
          <button type="button" aria-pressed={view === "inbox"} onClick={() => setView("inbox")}>
            Inbox
          </button>
          <button type="button" aria-pressed={view === "channel"} onClick={() => setView("channel")}>
            Channel
          </button>
        </nav>
      </header>
      <p className="error" role="alert">
        {error}
      </p>
      <section className="view" hidden={view !== "inbox"}>
        <parley-inbox cid={cid} />
      </section>
      <section className="view" hidden={view !== "channel"}>
        <parley-channel cid={cid} />
      </section>
    </div>
  );
}

function App() {
  const [client, setClient] = useState<ParleyClient>();
  return client ? (
    <ParleyProvider client={client}>
      <Chat />
    </ParleyProvider>
  ) : (
    <SignIn onClient={setClient} />
  );
}

createRoot(document.getElementById("root")!).render(<App />);
