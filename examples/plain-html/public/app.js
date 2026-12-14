// The plain HTML example: sign in, then the widget shows the inbox and one channel. The host page opens 1:1 and
// group channels through the client that Parley.init made.
const { Parley } = window;
const $ = (id) => document.getElementById(id);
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

async function getToken(user_id, name) {
  const res = await fetch("/token", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ user_id, name }),
  });
  const body = await res.json();
  if (!res.ok) throw new Error(body.error || "token request failed");
  return body;
}

$("signin-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const f = new FormData(ev.target);
  $("signin-error").textContent = "";
  try {
    const user_id = String(f.get("user_id"));
    const name = String(f.get("name") || user_id);
    const first = await getToken(user_id, name);
    let token = first.token;
    myId = user_id;
    const client = await Parley.init({
      baseUrl: String(f.get("server")),
      apiKey: first.api_key,
      locale: $("locale").value,
      tokenProvider: async () => {
        if (token) {
          const t = token;
          token = undefined;
          return t;
        }
        return (await getToken(user_id, name)).token;
      },
    });
    client.onState((s) => ($("state").textContent = s === "open" ? "" : s));
    client.store.subscribe((s) => {
      $("me").textContent = s.me ? s.me.name : "";
      $("total").textContent = s.totalUnread ? String(s.totalUnread) : "";
    });
    $("signin").hidden = true;
    $("app").hidden = false;
  } catch (err) {
    $("signin-error").textContent = err.message || String(err);
  }
});

function show(view) {
  for (const b of document.querySelectorAll("[data-view]")) b.setAttribute("aria-pressed", String(b.dataset.view === view));
  $("view-inbox").hidden = view !== "inbox";
  $("view-channel").hidden = view !== "channel";
}
for (const b of document.querySelectorAll("[data-view]")) b.addEventListener("click", () => show(b.dataset.view));

function open(cid) {
  $("inbox").setAttribute("cid", cid);
  $("channel").setAttribute("cid", cid);
}

async function guard(fn) {
  $("app-error").textContent = "";
  try {
    await fn();
  } catch (err) {
    $("app-error").textContent = err.message || String(err);
  }
}

$("dm-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  const other = new FormData(ev.target).get("other").trim();
  void guard(async () => {
    const item = await Parley.client.createChannel({ type: "messaging", members: [myId, other] });
    ev.target.reset();
    open(item.channel.cid);
  });
});

$("group-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  const f = new FormData(ev.target);
  const members = String(f.get("members"))
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean);
  void guard(async () => {
    const item = await Parley.client.createChannel({
      type: "messaging",
      id: String(f.get("id")),
      name: String(f.get("id")),
      members: [myId, ...members],
    });
    ev.target.reset();
    open(item.channel.cid);
  });
});

$("locale").addEventListener("change", (ev) => Parley.setLocale(ev.target.value));
