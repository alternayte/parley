---
title: Plain HTML
description: Add the Parley widget to a web page with one script tag and no build step.
sidebar:
  order: 1
---

The plain HTML example loads the widget from a script tag. The page has no build step. It shows:

- A sign-in form that gets a user token from the example's own backend.
- `Parley.init` with a token provider that gets a new token when the old one expires.
- The `<parley-inbox>` and `<parley-channel>` elements.
- A form that opens a 1:1 channel and a form that creates a group channel, through the client that `Parley.init` makes.
- A language switch between English and French.
- `host.html`: the widget in a page that has Tailwind and a global `button` rule of its own. The widget keeps its own
  theme.

The source is in `examples/plain-html`. The backend is `examples/shared/server.ts`. The Vue and React examples use the
same backend.

## Before you start

1. Start Parley. See [Docker Compose](/quickstart/compose/).
2. Install [Bun](https://bun.sh).
3. In the dashboard, create an app. Copy the API key and the app secret.
4. On the app page, add `http://localhost:5173` to the allowed browser origins. Save.

## Run the example

From the repository root:

```sh
bun install
cd examples/plain-html
PARLEY_API_KEY=<api key> PARLEY_APP_SECRET=<app secret> bun run start
```

The `start` script builds `@parley/client` and `@parley/widget`, then starts the backend on port 5173.

1. Open `http://localhost:5173` in two browsers.
2. In the first browser, sign in as `ana` on node 1.
3. In the second browser, sign in as `ben` on node 2.
4. As `ana`, type `ben` in the 1:1 field. Click **Open 1:1**.
5. Send a message. It shows in the inbox of `ben`.

## Environment variables

| Variable            | Default                                       | What it does                                      |
| ------------------- | --------------------------------------------- | ------------------------------------------------- |
| `PARLEY_API_KEY`    | none, required                                | The public API key of the app.                    |
| `PARLEY_APP_SECRET` | none, required                                | The app secret. The backend signs tokens with it. |
| `PARLEY_URLS`       | `http://localhost:8080,http://localhost:8090` | The Parley nodes that the sign-in form offers.    |
| `PORT`              | `5173`                                        | The port of the example backend.                  |

## Key code

The page loads the widget build. The backend serves it from `sdk/widget/dist`:

```html
<script src="/widget/parley-widget.js"></script>
...
<parley-inbox id="inbox"></parley-inbox>
<parley-channel id="channel"></parley-channel>
```

The backend answers `POST /token`. It upserts the user with a server token, then signs a user token that expires in
one hour. A real app takes the user ID from its own sign-in session:

```ts
if (url.pathname === "/token" && req.method === "POST") {
  const { user_id, name } = (await req.json()) as { user_id?: string; name?: string };
  // ...
  await upsertUser(user_id, name || user_id);
  const now = Math.floor(Date.now() / 1000);
  return Response.json({ token: sign({ user_id, iat: now, exp: now + 3600 }), api_key: apiKey });
}
```

The page starts the widget. The token provider returns the first token once. After that, it asks the backend for a
new token:

```js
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
```

The page opens a 1:1 channel through the same client. Then it sets the `cid` attribute of the elements:

```js
const item = await Parley.client.createChannel({ type: "messaging", members: [myId, other] });
$("inbox").setAttribute("cid", item.channel.cid);
$("channel").setAttribute("cid", item.channel.cid);
```

## Related pages

- [Vue example](/examples/vue/)
- [React example](/examples/react/)
- [Disclosure](/guides/disclosure/)
- [API reference](/reference/api/)
