// The ASP.NET Core example. A real app signs a user token after its own sign-in and takes the user ID from its
// session. This example takes the user ID from the sign-in form. POST /token upserts the user with a server token and
// returns a user token. POST /webhook checks the signature of a Parley webhook. The app secret never leaves the server.
//
//   PARLEY_API_KEY=... PARLEY_APP_SECRET=... PARLEY_WEBHOOK_SECRET=... dotnet run
using System.Text.Json.Serialization;
using System.Text.RegularExpressions;
using Microsoft.Extensions.FileProviders;
using Parley.Server.Sdk;

var builder = WebApplication.CreateBuilder(args);
var app = builder.Build();

var baseUrl = (Environment.GetEnvironmentVariable("PARLEY_URL") ?? "http://localhost:8080").TrimEnd('/');
var apiKey = Environment.GetEnvironmentVariable("PARLEY_API_KEY") ?? "";
var secret = Environment.GetEnvironmentVariable("PARLEY_APP_SECRET") ?? "";
var webhookSecret = Environment.GetEnvironmentVariable("PARLEY_WEBHOOK_SECRET") ?? "";
var port = Environment.GetEnvironmentVariable("PORT") ?? "5173";
if (apiKey == "" || secret == "")
{
    Console.Error.WriteLine("Set PARLEY_API_KEY and PARLEY_APP_SECRET. The dashboard shows both when you create an app.");
    return 1;
}

var parley = ParleyApi.ForServer(baseUrl, apiKey, secret);
var userIdPattern = new Regex("^[A-Za-z0-9_.@-]{1,64}$");

app.UseDefaultFiles();
app.UseStaticFiles();

// The widget build: sdk/widget/dist, after `bun run --cwd sdk/widget build`.
var widgetDir = Path.GetFullPath(Environment.GetEnvironmentVariable("PARLEY_WIDGET_DIR")
    ?? Path.Combine(app.Environment.ContentRootPath, "../../sdk/widget/dist"));
if (Directory.Exists(widgetDir))
    app.UseStaticFiles(new StaticFileOptions { FileProvider = new PhysicalFileProvider(widgetDir), RequestPath = "/widget" });
else
    app.Logger.LogWarning("No widget build in {Dir}. Run bun run --cwd sdk/widget build.", widgetDir);

app.MapPost("/token", async (TokenRequest req, CancellationToken ct) =>
{
    if (req.UserId is not { } userId || !userIdPattern.IsMatch(userId))
        return Results.BadRequest(new { error = "user_id: 1 to 64 of A-Z a-z 0-9 _ . @ -" });
    try
    {
        var users = new List<UserInput> { new() { Id = userId, Name = string.IsNullOrEmpty(req.Name) ? userId : req.Name } };
        await parley.UpsertUsersAsync(new UpsertUsersInBody { Users = users }, ct);
    }
    catch (Exception err) when (err is ApiException or HttpRequestException)
    {
        return Results.Json(new { error = "upsert user: " + err.Message }, statusCode: StatusCodes.Status502BadGateway);
    }
    var token = ParleyTokens.CreateUserToken(secret, userId, TimeSpan.FromHours(1));
    return Results.Json(new { token, api_key = apiKey, base_url = baseUrl });
});

app.MapPost("/webhook", async (HttpRequest req, ILogger<Program> log) =>
{
    if (webhookSecret == "") return Results.Problem("Set PARLEY_WEBHOOK_SECRET.", statusCode: StatusCodes.Status503ServiceUnavailable);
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
});

// ASPNETCORE_URLS overrides the address, for example http://0.0.0.0:5173 so that Parley in Docker reaches /webhook.
if (Environment.GetEnvironmentVariable("ASPNETCORE_URLS") is null) app.Urls.Add($"http://localhost:{port}");
app.Logger.LogInformation("Example on http://localhost:{Port}. Add this origin to the app's allowed origins in the dashboard.", port);
app.Run();
return 0;

record TokenRequest([property: JsonPropertyName("user_id")] string? UserId, [property: JsonPropertyName("name")] string? Name);
