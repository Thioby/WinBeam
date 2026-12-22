using System.Diagnostics;
using System.IO;
using System.Text;
using System.Text.Json;
using System.Text.RegularExpressions;

namespace WinBeam;

public record Viewer(string Address, long Since);
public record StreamInfo(int W, int H, int Fps, int Mbps, string Encoder);
public record Gpu(string Luid, string Name);

/// What the agent writes every second.
public record AgentState(double Ping, double Loss, double Sending, Viewer[] Viewers);

public record Status
{
    public bool Installed { get; init; }
    public bool Running { get; init; }
    public bool Autostart { get; init; }
    public bool Home { get; init; }
    public StreamInfo? Stream { get; init; }
    public string User { get; init; } = "";
    public string[] Urls { get; init; } = [];
    public Viewer[] Viewers { get; init; } = [];
    public Gpu[] Gpus { get; init; } = [];
    public string Login { get; init; } = "both";
    public int Fps { get; init; } = 60;
    public int Mbps { get; init; } = 40;
    public int Height { get; init; }
    public string Encoder { get; init; } = "auto";
}

/// All logic lives in winbeamctl.exe; the window only runs its commands.
public static partial class Engine
{
    private static readonly JsonSerializerOptions Json = new(JsonSerializerDefaults.Web);
    private static readonly string Exe = Path.Combine(AppContext.BaseDirectory, "winbeamctl.exe");
    private static readonly string StateFile = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.CommonApplicationData), "WinBeam", "state.json");

    [GeneratedRegex(@"^error(?:\[(\w+)\])?: (.*)$", RegexOptions.Multiline)] private static partial Regex ErrorLine();
    [GeneratedRegex(@"^Password: (\S+)", RegexOptions.Multiline)] private static partial Regex PasswordLine();

    private static async Task<string> Run(string command, object? input = null)
    {
        var psi = new ProcessStartInfo(Exe, command)
        {
            CreateNoWindow = true, UseShellExecute = false,
            RedirectStandardInput = true, RedirectStandardOutput = true, RedirectStandardError = true,
            StandardOutputEncoding = Encoding.UTF8, StandardErrorEncoding = Encoding.UTF8,
            StandardInputEncoding = new UTF8Encoding(false),
        };
        using var p = Process.Start(psi)!;
        if (input != null) await p.StandardInput.WriteAsync(JsonSerializer.Serialize(input, Json));
        p.StandardInput.Close();
        var output = p.StandardOutput.ReadToEndAsync();
        var errors = p.StandardError.ReadToEndAsync();
        await p.WaitForExitAsync();
        if (p.ExitCode == 0) return await output;
        var m = ErrorLine().Match(await errors);
        var key = "error." + m.Groups[1].Value;
        throw new InvalidOperationException(m.Groups[1].Success && Loc.Has(key) ? Loc.T(key) : Loc.T("error.unknown", m.Groups[2].Value.Trim()));
    }

    public static async Task<Status> GetStatus() => JsonSerializer.Deserialize<Status>(await Run("status"), Json)!;
    public static Task Start() => Run("start");
    public static Task Stop() => Run("stop");
    public static Task TrustNetwork() => Run("add-network");
    public static Task Set(object changes) => Run("set", changes);
    public static Task CheckLogin(string user, string password) => Run("check-login", new { User = user, Password = password });

    /// Returns the generated password, or null if one was already set.
    public static async Task<string?> Install()
    {
        var m = PasswordLine().Match(await Run("install"));
        return m.Success ? m.Groups[1].Value : null;
    }

    /// Reads live numbers straight from the file, without starting a program every second.
    public static AgentState? ReadState()
    {
        try
        {
            using var f = new FileStream(StateFile, FileMode.Open, FileAccess.Read, FileShare.ReadWrite | FileShare.Delete);
            return JsonSerializer.Deserialize<AgentState>(f, Json);
        }
        catch (Exception e) when (e is IOException or JsonException or UnauthorizedAccessException) { return null; }
    }
}
