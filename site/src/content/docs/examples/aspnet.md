---
title: ASP.NET Core
description: Mint user tokens and verify webhook signatures with the .NET server SDK, and serve the Parley widget.
sidebar:
  order: 5
---

The ASP.NET Core example is a minimal API on .NET 10. It uses `Parley.Server.Sdk` from `sdk/dotnet` through a project
reference. It shows:

- `POST /token`: upsert the user with `ParleyApi.ForServer`, then sign a user token with `ParleyTokens.CreateUserToken`.
- `POST /webhook`: check the signature of a Parley webhook call with `ParleyWebhooks.Verify`.
- A static page in `wwwroot` that loads the widget script, like the [plain HTML example](/examples/plain-html/).

The source is in `examples/aspnet`.

## Before you start

1. Start Parley. See [Docker Compose](/quickstart/compose/).
2. Install the .NET 10 SDK and [Bun](https://bun.sh).
3. In the dashboard, create an app. Copy the API key and the app secret.
4. On the app page, add `http://localhost:5173` to the allowed browser origins. Save.

## Run the example

The page loads the widget from `sdk/widget/dist`. Build the widget first. From the repository root:

```sh
bun install
bun run --cwd sdk/client build
bun run --cwd sdk/widget build
```

Then start the example:

```sh
cd examples/aspnet
PARLEY_API_KEY=<api key> PARLEY_APP_SECRET=<app secret> dotnet run
```

1. Open `http://localhost:5173` in two browsers.
2. Sign in as `ana` in one browser and as `ben` in the other.
3. As `ana`, open a 1:1 with `ben`. Send a message.

To build the example without a local .NET SDK, use the .NET SDK container that `scripts/gen-dotnet.sh` pins. Run this
command from the repository root:

```sh
docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e DOTNET_CLI_TELEMETRY_OPTOUT=1 -e DOTNET_NOLOGO=1 \
  -v "$PWD:/repo" -w /repo/examples/aspnet \
  mcr.microsoft.com/dotnet/sdk:10.0@sha256:90e7fd8e883c907d946b623372587fbca8c4f89e10823881f38409610c907fde \
  dotnet build
```

## Receive webhooks

Parley in Docker must reach the example. Parley also refuses private and loopback addresses by default.

1. Start the example on every interface:

   ```sh
   ASPNETCORE_URLS=http://0.0.0.0:5173 PARLEY_API_KEY=<api key> PARLEY_APP_SECRET=<app secret> dotnet run
   ```

2. Let the Parley nodes call the host. Put this file in `deploy/compose.override.yaml`:

   ```yaml
   services:
     parley:
       environment:
         PARLEY_ALLOW_PRIVATE_NETWORKS: "true"
       extra_hosts:
         - host.docker.internal:host-gateway
     parley-2:
       environment:
         PARLEY_ALLOW_PRIVATE_NETWORKS: "true"
       extra_hosts:
         - host.docker.internal:host-gateway
   ```

   Run `docker compose up -d --wait` in `deploy/` again.

3. In the dashboard, open **Webhooks**. Click **Add webhook**.
4. Set the URL to `http://host.docker.internal:5173/webhook`. Save.
5. Copy the webhook secret. The dashboard shows it only once.
6. Stop the example. Start it again with the webhook secret:

   ```sh
   ASPNETCORE_URLS=http://0.0.0.0:5173 PARLEY_API_KEY=<api key> PARLEY_APP_SECRET=<app secret> \
     PARLEY_WEBHOOK_SECRET=<webhook secret> dotnet run
   ```

7. Click **Send a test**. The example logs `webhook Webhook_test`.

For more about webhooks, see [Webhooks](/guides/webhooks/).

## Environment variables

| Variable                | Default                 | What it does                                                       |
| ----------------------- | ----------------------- | ------------------------------------------------------------------ |
| `PARLEY_URL`            | `http://localhost:8080` | The Parley base URL. The server and the browser both use it.       |
| `PARLEY_API_KEY`        | none, required          | The public API key of the app.                                     |
| `PARLEY_APP_SECRET`     | none, required          | The app secret. The server signs tokens with it.                   |
| `PARLEY_WEBHOOK_SECRET` | none                    | The webhook secret. Without it, `POST /webhook` returns 503.       |
| `PARLEY_WIDGET_DIR`     | `../../sdk/widget/dist` | The folder of the widget build. The server serves it at `/widget`. |
| `PORT`                  | `5173`                  | The port on `localhost`.                                           |
| `ASPNETCORE_URLS`       | none                    | The listen address. When you set it, the example ignores `PORT`.   |

## Key code

`ParleyApi.ForServer` makes a client that sends the API key and a new server token on each request:

```csharp
var parley = ParleyApi.ForServer(baseUrl, apiKey, secret);
```

`POST /token` upserts the user, then signs a user token that expires in one hour. A real app takes the user ID from its
own sign-in session. The example takes it from the sign-in form:

```csharp
app.MapPost("/token", async (TokenRequest req, CancellationToken ct) =>
{
    // ...
    var users = new List<UserInput> { new() { Id = userId, Name = string.IsNullOrEmpty(req.Name) ? userId : req.Name } };
    await parley.UpsertUsersAsync(new UpsertUsersInBody { Users = users }, ct);
    // ...
    var token = ParleyTokens.CreateUserToken(secret, userId, TimeSpan.FromHours(1));
    return Results.Json(new { token, api_key = apiKey, base_url = baseUrl });
});
```

`POST /webhook` reads the raw body. `ParleyWebhooks.Verify` checks `X-Parley-Signature` and `X-Parley-Timestamp`
against it and returns the typed event. It throws `ParleySignatureException` when the signature does not match or the
timestamp is older than five minutes:

```csharp
using var buf = new MemoryStream();
await req.Body.CopyToAsync(buf);
try
{
    var ev = ParleyWebhooks.Verify(webhookSecret, buf.ToArray(), req.Headers["X-Parley-Signature"], req.Headers["X-Parley-Timestamp"]);
    log.LogInformation("webhook {Type} {Cid}", ev.Type, ev.Cid);
    return Results.NoContent();
}
catch (ParleySignatureException err)
{
    log.LogWarning("webhook refused: {Reason}", err.Message);
    return Results.Unauthorized();
}
```

Pass the body exactly as Parley sends it. Do not parse and serialize it again before the check.

The page in `wwwroot/index.html` loads the widget, and `wwwroot/app.js` calls `Parley.init` with the token from
`POST /token`:

```js
const client = await Parley.init({
  baseUrl: first.base_url,
  apiKey: first.api_key,
  tokenProvider: async () => {
    // returns the first token once, then asks POST /token for a new one
  },
});
```

## Related pages

- [Next.js example](/examples/nextjs/)
- [Plain HTML example](/examples/plain-html/)
- [API reference](/reference/api/)
- [CLI reference](/reference/cli/)
