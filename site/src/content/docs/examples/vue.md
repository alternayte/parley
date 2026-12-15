---
title: Vue
description: Mount the Parley widget's custom elements in a Vue 3 app.
sidebar:
  order: 2
---

The Vue example is a Vue 3 app. Vue renders the host page. The widget's custom elements render the chat. It shows:

- A sign-in form that gets a user token from the example's own backend.
- `Parley.init` from the `@parley/widget` package, with a token provider.
- The unread total and the connection state in Vue refs, from the client store and `onState`.
- `<parley-inbox>` and `<parley-channel>` in Vue render functions.
- A form that opens a 1:1 channel.

The source is in `examples/vue`. The backend is `examples/shared/server.ts`. The backend bundles `src/main.ts` with Bun
and serves it as `/app.js`.

## Before you start

1. Start Parley. See [Docker Compose](/quickstart/compose/).
2. Install [Bun](https://bun.sh).
3. In the dashboard, create an app. Copy the API key and the app secret.
4. On the app page, add `http://localhost:5173` to the allowed browser origins. Save.

## Run the example

From the repository root:

```sh
bun install
cd examples/vue
PARLEY_API_KEY=<api key> PARLEY_APP_SECRET=<app secret> bun run start
```

The `start` script builds `@parley/client` and `@parley/widget`, then starts the backend on port 5173.

1. Open `http://localhost:5173` in two browsers.
2. Sign in as `ana` in one browser and as `ben` in the other.
3. As `ana`, open a 1:1 with `ben`. Send a message.

`bun run typecheck` checks the types of the example.

## Environment variables

| Variable            | Default                                       | What it does                                      |
| ------------------- | --------------------------------------------- | ------------------------------------------------- |
| `PARLEY_API_KEY`    | none, required                                | The public API key of the app.                    |
| `PARLEY_APP_SECRET` | none, required                                | The app secret. The backend signs tokens with it. |
| `PARLEY_URLS`       | `http://localhost:8080,http://localhost:8090` | The Parley nodes that the sign-in form offers.    |
| `PORT`              | `5173`                                        | The port of the example backend.                  |

## Key code

The app imports the widget package. The import defines the custom elements:

```ts
import { Parley } from "@parley/widget";
```

After sign-in, the app starts the widget and copies the client state into Vue refs:

```ts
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
```

The render function passes the channel to the elements as the `cid` attribute:

```ts
h("section", { class: "view", hidden: view.value !== "inbox" }, [h("parley-inbox", { cid: cid.value || undefined })]),
h("section", { class: "view", hidden: view.value !== "channel" }, [h("parley-channel", { cid: cid.value || undefined })]),
```

The example uses render functions, so it needs no template compiler. If you use templates, tell the compiler that the
`parley-` tags are custom elements:

```ts
compilerOptions.isCustomElement = (tag) => tag.startsWith("parley-");
```

## Related pages

- [Plain HTML example](/examples/plain-html/)
- [React example](/examples/react/)
- [API reference](/reference/api/)
