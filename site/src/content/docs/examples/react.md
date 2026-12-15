---
title: React
description: Use the Parley widget and the @parley/react hooks in a React app.
sidebar:
  order: 3
---

The React example is a React 19 app. The widget's custom elements render the chat. The `@parley/react` hooks give the
host page the user, the unread total and the connection state from the same client. It shows:

- A sign-in form that gets a user token from the example's own backend.
- `Parley.init` from `@parley/widget`, with a token provider.
- `ParleyProvider`, `useParley` and `useInbox` from `@parley/react`.
- JSX types for the `parley-` elements.
- A form that opens a 1:1 channel.

The source is in `examples/react`. The backend is `examples/shared/server.ts`. The backend bundles `src/main.tsx` with
Bun and serves it as `/app.js`.

## Before you start

1. Start Parley. See [Docker Compose](/quickstart/compose/).
2. Install [Bun](https://bun.sh).
3. In the dashboard, create an app. Copy the API key and the app secret.
4. On the app page, add `http://localhost:5173` to the allowed browser origins. Save.

## Run the example

From the repository root:

```sh
bun install
cd examples/react
PARLEY_API_KEY=<api key> PARLEY_APP_SECRET=<app secret> bun run start
```

The `start` script builds `@parley/client`, `@parley/widget` and `@parley/react`, then starts the backend on port 5173.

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

React needs types for the custom elements:

```tsx
declare module "react" {
  namespace JSX {
    interface IntrinsicElements {
      "parley-inbox": { cid?: string };
      "parley-channel": { cid?: string };
      "parley-launcher": object;
    }
  }
}
```

`Parley.init` returns the client. The app gives it to `ParleyProvider`:

```tsx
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
```

The hooks read the client store. The host page opens a 1:1 channel with the client from `useParley`:

```tsx
const client = useParley();
const { me, totalUnread, connection } = useInbox();
// ...
const item = await client.createChannel({ type: "messaging", members: [me!.id, other] });
setCid(item.channel.cid);
```

The elements take the channel as the `cid` attribute:

```tsx
<parley-inbox cid={cid} />
<parley-channel cid={cid} />
```

## Related pages

- [Next.js example](/examples/nextjs/)
- [Plain HTML example](/examples/plain-html/)
- [API reference](/reference/api/)
