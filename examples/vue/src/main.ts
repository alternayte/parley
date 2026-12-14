// The Vue 3 example. Vue renders the host page; the widget's custom elements render the chat.
// The render functions below need no template compiler; with templates, set
// compilerOptions.isCustomElement = (tag) => tag.startsWith("parley-").
import { Parley } from "@parley/widget";
import { createApp, defineComponent, h, ref, type Ref } from "vue";

interface Session {
  me: string;
  total: Ref<number>;
  state: Ref<string>;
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

const SignIn = defineComponent({
  emits: ["signed-in"],
  setup(_, { emit }) {
    const servers = ref<string[]>([]);
    const server = ref("");
    const userId = ref("");
    const name = ref("");
    const error = ref("");
    fetch("/servers")
      .then((r) => r.json())
      .then((s: string[]) => {
        servers.value = s;
        server.value = s[0] ?? "";
      });
    const submit = async (e: Event) => {
      e.preventDefault();
      error.value = "";
      try {
        const user_id = userId.value;
        const display = name.value || user_id;
        const first = await getToken(user_id, display);
        let token: string | undefined = first.token;
        const total = ref(0);
        const state = ref("");
        const client = await Parley.init({
          baseUrl: server.value,
          apiKey: first.api_key,
          tokenProvider: async () => {
            if (token) {
              const t = token;
              token = undefined;
              return t;
            }
            return (await getToken(user_id, display)).token;
          },
        });
        client.onState((s) => (state.value = s === "open" ? "" : s));
        client.store.subscribe((s) => (total.value = s.totalUnread));
        emit("signed-in", { me: user_id, total, state } satisfies Session);
      } catch (err) {
        error.value = err instanceof Error ? err.message : String(err);
      }
    };
    return () =>
      h("main", { id: "signin", class: "card" }, [
        h("h1", "Parley example (Vue)"),
        h("form", { onSubmit: submit }, [
          h("label", [
            "Server",
            h(
              "select",
              { id: "server", value: server.value, onChange: (e: Event) => (server.value = (e.target as HTMLSelectElement).value) },
              servers.value.map((s, i) => h("option", { value: s }, `Node ${i + 1} (${new URL(s).host})`)),
            ),
          ]),
          h("label", [
            "User ID",
            h("input", {
              required: true,
              autocomplete: "off",
              value: userId.value,
              onInput: (e: Event) => (userId.value = (e.target as HTMLInputElement).value),
            }),
          ]),
          h("label", [
            "Display name",
            h("input", {
              autocomplete: "off",
              value: name.value,
              onInput: (e: Event) => (name.value = (e.target as HTMLInputElement).value),
            }),
          ]),
          h("button", { type: "submit" }, "Sign in"),
          h("p", { class: "error", role: "alert" }, error.value),
        ]),
      ]);
  },
});

const Chat = defineComponent({
  props: { session: { type: Object as () => Session, required: true } },
  setup(props) {
    const other = ref("");
    const cid = ref("");
    const view = ref<"inbox" | "channel">("inbox");
    const error = ref("");
    const open1to1 = async (e: Event) => {
      e.preventDefault();
      error.value = "";
      try {
        const item = await Parley.client!.createChannel({ type: "messaging", members: [props.session.me, other.value.trim()] });
        cid.value = item.channel.cid;
        other.value = "";
      } catch (err) {
        error.value = err instanceof Error ? err.message : String(err);
      }
    };
    const tab = (v: "inbox" | "channel", label: string) =>
      h("button", { type: "button", "aria-pressed": String(view.value === v), onClick: () => (view.value = v) }, label);
    return () =>
      h("div", { id: "app" }, [
        h("header", { class: "top" }, [
          h("strong", props.session.me),
          h("span", { class: "badge", id: "total" }, props.session.total.value ? String(props.session.total.value) : ""),
          h("span", { class: "state", id: "state" }, props.session.state.value),
          h("form", { class: "inline", onSubmit: open1to1 }, [
            h("input", {
              required: true,
              placeholder: "User ID for a 1:1",
              autocomplete: "off",
              value: other.value,
              onInput: (e: Event) => (other.value = (e.target as HTMLInputElement).value),
            }),
            h("button", { type: "submit" }, "Open 1:1"),
          ]),
          h("nav", { class: "views" }, [tab("inbox", "Inbox"), tab("channel", "Channel")]),
        ]),
        h("p", { class: "error", role: "alert" }, error.value),
        h("section", { class: "view", hidden: view.value !== "inbox" }, [h("parley-inbox", { cid: cid.value || undefined })]),
        h("section", { class: "view", hidden: view.value !== "channel" }, [h("parley-channel", { cid: cid.value || undefined })]),
      ]);
  },
});

createApp(
  defineComponent({
    setup() {
      const session = ref<Session>();
      return () => (session.value ? h(Chat, { session: session.value }) : h(SignIn, { onSignedIn: (s: Session) => (session.value = s) }));
    },
  }),
).mount("#root");
