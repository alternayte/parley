// The ASP.NET Core example page: sign in through POST /token, then the widget shows the inbox and one channel.
const { Parley } = window;
const $ = (id) => document.getElementById(id);
let myId;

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
      baseUrl: first.base_url,
      apiKey: first.api_key,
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

$("dm-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  const other = String(new FormData(ev.target).get("other")).trim();
  $("app-error").textContent = "";
  Parley.client
    .createChannel({ type: "messaging", members: [myId, other] })
    .then((item) => {
      ev.target.reset();
      $("inbox").setAttribute("cid", item.channel.cid);
      $("channel").setAttribute("cid", item.channel.cid);
    })
    .catch((err) => ($("app-error").textContent = err.message || String(err)));
});
