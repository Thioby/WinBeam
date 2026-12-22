using System.Windows;

namespace WinBeam;

public partial class App : Application
{
    private static Mutex? _single;

    protected override void OnStartup(StartupEventArgs e)
    {
        _single = new Mutex(true, "WinBeam.Window", out var first);
        if (!first) { Shutdown(); return; }
        base.OnStartup(e);
    }
}
