using System.Net.NetworkInformation;
using System.Runtime.InteropServices;

namespace WinBeam;

public record Sample(double Cpu, double Gpu, string GpuNote, double Network, double LinkSpeed);

/// CPU, GPU and network use from Windows performance counters, the same ones
/// Task Manager uses.
public sealed class Meter
{
    private const uint AsDouble = 0x200, NoCap100 = 0x8000, MoreData = 0x800007D2;

    [DllImport("pdh.dll", CharSet = CharSet.Unicode)] private static extern uint PdhOpenQueryW(string? source, nint data, out nint query);
    [DllImport("pdh.dll", CharSet = CharSet.Unicode)] private static extern uint PdhAddEnglishCounterW(nint query, string path, nint data, out nint counter);
    [DllImport("pdh.dll")] private static extern uint PdhCollectQueryData(nint query);
    [DllImport("pdh.dll")] private static extern uint PdhGetFormattedCounterValue(nint counter, uint format, nint type, out Value v);
    [DllImport("pdh.dll", CharSet = CharSet.Unicode)] private static extern uint PdhGetFormattedCounterArrayW(nint counter, uint format, ref uint size, out uint count, nint buffer);

    [StructLayout(LayoutKind.Explicit, Size = 16)] private struct Value { [FieldOffset(0)] public uint Status; [FieldOffset(8)] public double Number; }
    [StructLayout(LayoutKind.Sequential)] private struct Item { public nint Name; public Value V; }

    private readonly nint _query, _cpu, _gpu;
    private long _bytes = -1, _time;
    private string _adapter = "";

    public volatile Gpu[] Gpus = [];

    public Meter()
    {
        PdhOpenQueryW(null, 0, out _query);
        PdhAddEnglishCounterW(_query, @"\Processor Information(_Total)\% Processor Utility", 0, out _cpu);
        PdhAddEnglishCounterW(_query, @"\GPU Engine(*)\Utilization Percentage", 0, out _gpu);
        PdhCollectQueryData(_query);
    }

    public Sample Read()
    {
        PdhCollectQueryData(_query);
        var cpu = PdhGetFormattedCounterValue(_cpu, AsDouble | NoCap100, 0, out var v) == 0 && v.Status <= 1 ? Math.Clamp(v.Number, 0, 100) : double.NaN;
        var (gpu, note) = ReadGpu();
        var (network, speed) = ReadNetwork();
        return new Sample(cpu, gpu, note, network, speed);
    }

    /// A GPU has several engines (3D, video encoding...). Like Task Manager, take
    /// the busiest one. The chart shows the busier GPU.
    private (double, string) ReadGpu()
    {
        uint size = 0;
        if (PdhGetFormattedCounterArrayW(_gpu, AsDouble, ref size, out _, 0) != MoreData) return (double.NaN, "");
        size += 16384; // new processes may appear between the two calls
        var buffer = Marshal.AllocHGlobal((int)size);
        var engines = new Dictionary<string, double>();
        try
        {
            if (PdhGetFormattedCounterArrayW(_gpu, AsDouble, ref size, out var count, buffer) != 0) return (double.NaN, "");
            for (var i = 0; i < count; i++)
            {
                var item = Marshal.PtrToStructure<Item>(buffer + i * Marshal.SizeOf<Item>());
                if (item.V.Status > 1) continue;
                var name = Marshal.PtrToStringUni(item.Name) ?? "";
                var at = name.IndexOf("luid_", StringComparison.Ordinal);
                if (at < 0) continue;
                var key = name[at..].ToLowerInvariant(); // without the process id
                engines[key] = engines.GetValueOrDefault(key) + item.V.Number;
            }
        }
        finally { Marshal.FreeHGlobal(buffer); }

        var gpus = Gpus.Select(g => (Name: Short(g.Name), Load: Math.Min(100, engines.Where(e => e.Key.StartsWith(g.Luid)).Select(e => e.Value).DefaultIfEmpty(0).Max()))).ToArray();
        return gpus.Length == 0 ? (double.NaN, "") : (gpus.Max(g => g.Load), string.Join(", ", gpus.Select(g => $"{g.Name} {g.Load:0}%")));
    }

    private static string Short(string n) => n.Contains("NVIDIA") ? "NVIDIA" : n.Contains("Intel") ? "Intel" : n.Contains("AMD") || n.Contains("Radeon") ? "AMD" : n;

    /// All traffic of the network adapter, both ways, and its nominal speed, in Mbit/s.
    private (double, double) ReadNetwork()
    {
        var n = NetworkInterface.GetAllNetworkInterfaces().FirstOrDefault(n => n.OperationalStatus == OperationalStatus.Up
            && n.NetworkInterfaceType != NetworkInterfaceType.Loopback && n.GetIPProperties().GatewayAddresses.Any(g => g.Address.GetAddressBytes().Length == 4));
        if (n == null) { _bytes = -1; return (double.NaN, 0); }
        var s = n.GetIPStatistics();
        var (bytes, time) = (s.BytesReceived + s.BytesSent, Environment.TickCount64);
        var rate = _bytes >= 0 && _adapter == n.Id && bytes >= _bytes && time > _time ? (bytes - _bytes) * 8e-3 / (time - _time) : double.NaN;
        (_bytes, _time, _adapter) = (bytes, time, n.Id);
        return (rate, n.Speed / 1e6);
    }
}
