// SCN-INT-006 check of Parley.Server.Sdk against a running node. The Go test TestSCN_INT_006_ServerSDKs runs it in
// a .NET SDK container with the environment below and expects exit code 0.
using System.Net.Http.Headers;
using System.Text;
using System.Text.Json;
using Parley.Server.Sdk;

static string Env(string k) => Environment.GetEnvironmentVariable(k) ?? throw new Exception(k + " is not set");

var baseUrl = Env("PARLEY_URL");
var apiKey = Env("PARLEY_API_KEY");
var secret = Env("PARLEY_SECRET");
var run = Env("RUN_ID");
var api = ParleyApi.ForServer(baseUrl, apiKey, secret);

var a = $"{run}-net-a";
var b = $"{run}-net-b";
await api.UpsertUsersAsync(new UpsertUsersInBody { Users = new List<UserInput> { new() { Id = a, Name = "NET A" }, new() { Id = b, Name = "NET B" } } });
await api.CreateChannelAsync(new CreateChannelInBody
{
    Type = "messaging",
    Id = $"{run}-net",
    Members = new List<MemberIn> { new() { User_id = a }, new() { User_id = b } },
});
var sent = await api.SendMessageAsync("messaging", $"{run}-net", new SendInBody { User_id = a, Text = "from the .NET SDK" });
if (sent.Text != "from the .NET SDK") throw new Exception("the message text came back changed");

var token = ParleyTokens.CreateUserToken(secret, a, TimeSpan.FromMinutes(10));
using var http = new HttpClient();
var req = new HttpRequestMessage(HttpMethod.Get, baseUrl.TrimEnd('/') + "/v1/channels");
req.Headers.Add("Parley-Api-Key", apiKey);
req.Headers.Authorization = new AuthenticationHeaderValue("Bearer", token);
var res = await http.SendAsync(req);
var text = await res.Content.ReadAsStringAsync();
if (!res.IsSuccessStatusCode || !text.Contains($"\"messaging:{run}-net\"")) throw new Exception($"the user token did not work: {(int)res.StatusCode}");

var body = Convert.FromBase64String(Env("WEBHOOK_BODY_B64"));
var ev = ParleyWebhooks.Verify(Env("WEBHOOK_SECRET"), body, Env("WEBHOOK_SIG"), Env("WEBHOOK_TS"));
if (ev.Type != WebhookPayloadType.Webhook_test) throw new Exception("the typed event has type " + ev.Type);
var changed = Encoding.UTF8.GetBytes(Encoding.UTF8.GetString(body).TrimEnd().TrimEnd('}') + " }");
try
{
    ParleyWebhooks.Verify(Env("WEBHOOK_SECRET"), changed, Env("WEBHOOK_SIG"), Env("WEBHOOK_TS"));
    throw new Exception("a changed body passed the signature check");
}
catch (ParleySignatureException) { }
Console.WriteLine("ok");
