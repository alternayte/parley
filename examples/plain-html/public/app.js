// The plain HTML example: sign in, open 1:1 and group channels, read history, send and receive in realtime.
// Message text is always set with textContent, so markup in a message stays inert text.
import { ParleyClient } from "/client/index.js";

const $ = (id) => document.getElementById(id);
let client;
let current; // the open channel ID
let myId;

fetch("/servers")
  .then((res) => res.json())
  .then((nodes) =>
    nodes.forEach((url, i) => {
      const o = document.createElement("option");
      o.value = url;
      o.textContent = `Node ${i + 1} (${new URL(url).host})`;
      $("server").append(o);
    }),
  );

$("signin-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const f = new FormData(ev.target);
  $("signin-error").textContent = "";
  try {
    const user_id = String(f.get("user_id"));
    const name = String(f.get("name") || user_id);
    const getToken = async () => {
      const res = await fetch("/token", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ user_id, name }),
      });
      const body = await res.json();
      if (!res.ok) throw new Error(body.error || "token request failed");
      return body;
    };
    const first = await getToken();
    let token = first.token;
    myId = user_id;
    client = new ParleyClient({
      baseUrl: String(f.get("server")),
      apiKey: first.api_key,
      tokenProvider: async () => {
        if (token) {
          const t = token;
          token = undefined;
          return t;
        }
        return (await getToken()).token;
      },
      onError: (err) => console.warn("parley:", err),
    });
    client.onState((s) => ($("state").textContent = s === "open" ? "" : s));
    client.store.subscribe(render);
    await client.connect();
    $("signin").hidden = true;
    $("app").hidden = false;
  } catch (err) {
    $("signin-error").textContent = err.message || String(err);
  }
});

$("dm-form").addEventListener("submit", (ev) =>
  guard(ev, async (f) => {
    const other = String(f.get("other")).trim();
    const item = await client.createChannel({ type: "messaging", members: [myId, other] });
    await openChannel(item.channel.cid);
  }),
);

$("group-form").addEventListener("submit", (ev) =>
  guard(ev, async (f) => {
    const members = String(f.get("members"))
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    const id = String(f.get("id")).trim();
    const item = await client.createChannel({ type: "messaging", id, name: id, members: [myId, ...members] });
    await openChannel(item.channel.cid);
  }),
);

$("composer").addEventListener("submit", (ev) => {
  ev.preventDefault();
  const input = ev.target.elements.text;
  const text = input.value.trim();
  if (!text || !current) return;
  input.value = "";
  client.sendMessage(current, { text }).done.catch((err) => ($("app-error").textContent = err.message));
});

$("older").addEventListener("click", async () => {
  const st = client.store.channel(current);
  const oldest = st?.messages.find((m) => m.status === "sent" && !m.parent_id);
  if (oldest) await client.loadHistory(current, { before: oldest.seq, limit: 50 });
});

async function guard(ev, fn) {
  ev.preventDefault();
  $("app-error").textContent = "";
  try {
    await fn(new FormData(ev.target));
    ev.target.reset();
  } catch (err) {
    $("app-error").textContent = err.message || String(err);
  }
}

async function openChannel(cid) {
  current = cid;
  $("composer").hidden = false;
  $("older").hidden = false;
  await client.loadHistory(cid, { limit: 50 });
  await client.markRead(cid);
  render(client.store.snapshot());
}

function channelTitle(st) {
  if (st.channel.name) return st.channel.name;
  const others = st.members.filter((m) => m.user.id !== myId).map((m) => m.user.name || m.user.id);
  return others.join(", ") || st.cid;
}

function render(snap) {
  $("me").textContent = snap.me ? snap.me.name || snap.me.id : "";
  $("total").textContent = snap.totalUnread ? String(snap.totalUnread) : "";

  const list = $("channels");
  list.replaceChildren(
    ...snap.order
      .map((cid) => snap.channels.get(cid))
      .filter(Boolean)
      .map((st) => {
        const li = document.createElement("li");
        const b = document.createElement("button");
        b.type = "button";
        b.className = st.cid === current ? "active" : "";
        b.textContent = channelTitle(st);
        if (st.unreadCount && st.cid !== current) {
          const badge = document.createElement("span");
          badge.className = "badge";
          badge.textContent = String(st.unreadCount);
          b.append(" ", badge);
        }
        b.addEventListener("click", () => openChannel(st.cid));
        li.append(b);
        return li;
      }),
  );

  const st = current && snap.channels.get(current);
  if (!st) return;
  $("title").textContent = channelTitle(st);
  const ol = $("messages");
  const atBottom = ol.scrollHeight - ol.scrollTop - ol.clientHeight < 40;
  ol.replaceChildren(
    ...st.messages
      .filter((m) => !m.parent_id || m.show_in_channel)
      .map((m) => {
        const li = document.createElement("li");
        li.className = (m.user && m.user.id === myId ? "mine " : "") + m.status + (m.type === "deleted" ? " deleted" : "");
        const who = document.createElement("span");
        who.className = "who";
        who.textContent = m.type === "system" ? "System" : m.user ? m.user.name || m.user.id : "";
        const text = document.createElement("span");
        text.className = "text";
        text.textContent = m.type === "deleted" ? "Message deleted" : m.text;
        li.append(who, text);
        if (m.status === "pending") li.title = "Sending";
        if (m.status === "failed") li.title = "Not sent";
        return li;
      }),
  );
  if (atBottom) ol.scrollTop = ol.scrollHeight;
  if (st.unreadCount && document.visibilityState === "visible") client.markRead(current).catch(() => {});
}

document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "visible" && current) client.markRead(current).catch(() => {});
});
