// Parley server SDK for .NET: hand-written helpers beside the generated client (Generated.cs).
using System.Net.Http.Headers;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;

namespace Parley.Server.Sdk;

/// <summary>Creates user and server tokens, signed with an app secret (HS256).</summary>
public static class ParleyTokens
{
    private static string B64(byte[] b) => Convert.ToBase64String(b).TrimEnd('=').Replace('+', '-').Replace('/', '_');

    private static string Sign(string secret, Dictionary<string, object> claims)
    {
        var head = B64(Encoding.UTF8.GetBytes("{\"alg\":\"HS256\",\"typ\":\"JWT\"}"));
        var body = B64(JsonSerializer.SerializeToUtf8Bytes(claims));
        using var mac = new HMACSHA256(Encoding.UTF8.GetBytes(secret));
        var sig = B64(mac.ComputeHash(Encoding.ASCII.GetBytes(head + "." + body)));
        return head + "." + body + "." + sig;
    }

    private static long Now() => DateTimeOffset.UtcNow.ToUnixTimeSeconds();

    /// <summary>Makes a user token. A null ttl makes a token without expiry, which an app that requires expiry refuses.</summary>
    public static string CreateUserToken(string secret, string userId, TimeSpan? ttl = null)
    {
        if (string.IsNullOrEmpty(userId)) throw new ArgumentException("the user ID is empty", nameof(userId));
        var now = Now();
        var claims = new Dictionary<string, object> { ["user_id"] = userId, ["iat"] = now };
        var life = ttl ?? TimeSpan.FromHours(1);
        if (life > TimeSpan.Zero) claims["exp"] = now + (long)life.TotalSeconds;
        return Sign(secret, claims);
    }

    /// <summary>Makes a server token. It acts for the customer's backend.</summary>
    public static string CreateServerToken(string secret) =>
        Sign(secret, new Dictionary<string, object> { ["server"] = true, ["iat"] = Now() });
}

/// <summary>Adds the app's API key and a fresh server token to every request.</summary>
public sealed class ParleyServerAuth : DelegatingHandler
{
    private readonly string _apiKey;
    private readonly string _secret;

    public ParleyServerAuth(string apiKey, string secret, HttpMessageHandler? inner = null) : base(inner ?? new HttpClientHandler())
    {
        _apiKey = apiKey;
        _secret = secret;
    }

    protected override Task<HttpResponseMessage> SendAsync(HttpRequestMessage request, CancellationToken cancellationToken)
    {
        request.Headers.Remove("Parley-Api-Key");
        request.Headers.Add("Parley-Api-Key", _apiKey);
        request.Headers.Authorization = new AuthenticationHeaderValue("Bearer", ParleyTokens.CreateServerToken(_secret));
        return base.SendAsync(request, cancellationToken);
    }
}

public partial class ParleyApi
{
    /// <summary>Makes a client that sends the app's API key and a server token on every request.</summary>
    public static ParleyApi ForServer(string baseUrl, string apiKey, string secret)
    {
        var http = new HttpClient(new ParleyServerAuth(apiKey, secret)) { BaseAddress = new Uri(baseUrl.TrimEnd('/') + "/") };
        return new ParleyApi(http);
    }
}

/// <summary>The error of ParleyWebhooks.Verify.</summary>
public sealed class ParleySignatureException : Exception
{
    public ParleySignatureException(string message) : base(message) { }
}

/// <summary>Checks webhook signatures and returns typed events.</summary>
public static class ParleyWebhooks
{
    /// <summary>
    /// Checks X-Parley-Signature and X-Parley-Timestamp against the raw body and returns the event.
    /// Pass the body exactly as received.
    /// </summary>
    public static WebhookPayload Verify(string secret, byte[] body, string? signature, string? timestamp, TimeSpan? tolerance = null)
    {
        if (!long.TryParse(timestamp, out var ts)) throw new ParleySignatureException("X-Parley-Timestamp is missing");
        var age = Math.Abs(DateTimeOffset.UtcNow.ToUnixTimeSeconds() - ts);
        if (age > (tolerance ?? TimeSpan.FromMinutes(5)).TotalSeconds) throw new ParleySignatureException("the timestamp is outside the tolerance");
        var sig = (signature ?? "").Trim();
        if (!sig.StartsWith("v1=", StringComparison.Ordinal)) throw new ParleySignatureException("X-Parley-Signature is missing or not v1");
        byte[] got;
        try { got = Convert.FromHexString(sig[3..]); }
        catch (FormatException) { throw new ParleySignatureException("X-Parley-Signature is not hex"); }
        using var mac = new HMACSHA256(Encoding.UTF8.GetBytes(secret));
        var prefix = Encoding.ASCII.GetBytes(ts + ".");
        var data = new byte[prefix.Length + body.Length];
        prefix.CopyTo(data, 0);
        body.CopyTo(data, prefix.Length);
        var want = mac.ComputeHash(data);
        if (!CryptographicOperations.FixedTimeEquals(got, want)) throw new ParleySignatureException("the signature does not match the body");
        return JsonSerializer.Deserialize<WebhookPayload>(body) ?? throw new ParleySignatureException("the body is not an event");
    }
}
